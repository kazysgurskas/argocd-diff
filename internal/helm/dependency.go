package helm

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/Masterminds/semver/v3"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/downloader"
	"helm.sh/helm/v4/pkg/getter"
	repo "helm.sh/helm/v4/pkg/repo/v1"
)

// BuildDependencies returns a directory from which the chart at chartPath
// can be templated, with every dependency that its Chart.yaml declares
// under charts/. If all dependencies are already there, in versions that
// satisfy Chart.yaml, it returns chartPath. Otherwise it copies the chart,
// and the local charts that its file:// dependencies point to, below
// scratchDir, keeping their relative layout. It then builds the
// dependencies in the copy as `helm dependency build` would. When the
// chart has a Chart.lock, the lock pins the versions. Otherwise the
// version ranges are resolved and a Chart.lock is written in the copy.
// Nothing is written to the chart itself. A file:// dependency never
// counts as present, because its source can change without a version bump
// and an archive of it may be stale.
//
// The chart and its file:// dependencies must be in the repository checked
// out at repositoryRoot. Helm follows the symbolic links in a chart, so a
// link that leads outside the repository is an error, as in ArgoCD.
func BuildDependencies(chartPath, repositoryRoot, scratchDir string) (string, error) {
	if err := checkLinks(chartPath, repositoryRoot); err != nil {
		return "", fmt.Errorf("load chart %s: %w", chartPath, err)
	}
	c, err := loader.Load(chartPath)
	if err != nil {
		return "", fmt.Errorf("load chart %s: %w", chartPath, err)
	}
	if !hasMissingDependencies(c) {
		return chartPath, nil
	}

	absPath, err := filepath.Abs(chartPath)
	if err != nil {
		return "", err
	}
	absRoot, err := filepath.Abs(repositoryRoot)
	if err != nil {
		return "", err
	}
	for _, dir := range localChartDirectories(absPath, c) {
		if err := checkLinks(dir, absRoot); err != nil {
			return "", fmt.Errorf("copy %s: %w", dir, err)
		}
		if err := copyDirectory(dir, scratchPath(scratchDir, dir)); err != nil {
			return "", fmt.Errorf("copy %s: %w", dir, err)
		}
	}
	copyPath := scratchPath(scratchDir, absPath)

	// With a Chart.lock, the manager downloads only from repositories listed
	// in a repositories.yaml. The chart's repositories are written to a
	// temporary repositories.yaml instead of being added to the user's.
	// Downloads go to a scratch content cache instead of the user's Helm
	// cache.
	repositoryDir, err := os.MkdirTemp("", "argocd-diff-repositories-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(repositoryDir) }()
	settings := cli.New()
	settings.RepositoryConfig = filepath.Join(repositoryDir, "repositories.yaml")
	settings.RepositoryCache = repositoryDir
	settings.ContentCache = filepath.Join(repositoryDir, "content")
	var repositories []string
	for _, dependency := range c.Metadata.Dependencies {
		if url := dependency.Repository; strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://") {
			repositories = append(repositories, url)
		}
	}
	if err := writeRepositories(settings.RepositoryConfig, repositories); err != nil {
		return "", err
	}
	registryClient, err := newRegistryClient(settings)
	if err != nil {
		return "", err
	}

	slog.Info("building chart dependencies", "chart", c.Name(), "path", chartPath, "dependencies", len(c.Metadata.Dependencies))
	manager := &downloader.Manager{
		Out:              io.Discard,
		ChartPath:        copyPath,
		Getters:          getter.All(settings),
		RegistryClient:   registryClient,
		RepositoryConfig: settings.RepositoryConfig,
		RepositoryCache:  settings.RepositoryCache,
		ContentCache:     settings.ContentCache,
	}
	if err := manager.Build(); err != nil {
		return "", fmt.Errorf("build dependencies of chart %s: %w", c.Name(), err)
	}
	return copyPath, nil
}

// checkLinks returns an error when dir is not in the directory root, or when
// a symbolic link in dir is absolute or leads out of root. If the target of
// a link is missing, that is left for Helm to report.
func checkLinks(dir, root string) error {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return err
	}
	repository, err := os.OpenRoot(filepath.Clean(root))
	if err != nil {
		return err
	}
	defer func() { _ = repository.Close() }()
	if _, err := repository.Stat(rel); err != nil {
		return err
	}
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if _, err := repository.Stat(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("symbolic link out of the repository: %w", err)
		}
		return nil
	})
}

// hasMissingDependencies reports whether a dependency that the chart
// declares is not under charts/ in a version that satisfies the
// declaration, or comes from a file:// path.
func hasMissingDependencies(c *chart.Chart) bool {
	for _, declared := range c.Metadata.Dependencies {
		if strings.HasPrefix(declared.Repository, "file://") || !hasDependency(c, declared) {
			return true
		}
	}
	return false
}

// hasDependency reports whether a chart loaded from charts/ has the
// declared name and a version that satisfies the declared constraint.
func hasDependency(c *chart.Chart, declared *chart.Dependency) bool {
	for _, loaded := range c.Dependencies() {
		if loaded.Name() == declared.Name && satisfies(declared.Version, loaded.Metadata.Version) {
			return true
		}
	}
	return false
}

// satisfies reports whether version meets constraint. Any version meets an
// empty constraint.
func satisfies(constraint, version string) bool {
	if constraint == "" {
		return true
	}
	want, err := semver.NewConstraint(constraint)
	if err != nil {
		return false
	}
	got, err := semver.NewVersion(version)
	return err == nil && want.Check(got)
}

// localChartDirectories returns the chart's directory dir and the
// directories that its file:// dependencies point to. Helm resolves them
// relative to the chart unless they are absolute.
func localChartDirectories(dir string, c *chart.Chart) []string {
	dirs := []string{dir}
	for _, dependency := range c.Metadata.Dependencies {
		path, ok := strings.CutPrefix(dependency.Repository, "file://")
		if !ok {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		dirs = append(dirs, filepath.Clean(path))
	}
	return dirs
}

// scratchPath returns the path below scratchDir that mirrors the absolute
// path dir, so that the relative paths between copied charts stay valid.
func scratchPath(scratchDir, dir string) string {
	return filepath.Join(scratchDir, strings.TrimPrefix(dir, filepath.VolumeName(dir)))
}

// copyDirectory copies the tree at src to dst. It follows symbolic links,
// so that the copy does not depend on files outside it, and it skips .git
// directories.
func copyDirectory(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if entry.Type()&fs.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
			info, err := os.Stat(resolved)
			if err != nil {
				return err
			}
			if info.IsDir() {
				return copyDirectory(resolved, target)
			}
			return copyFile(resolved, target, info.Mode().Perm())
		}
		if entry.IsDir() {
			if entry.Name() == ".git" && path != src {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0o755)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return copyFile(path, target, info.Mode().Perm())
	})
}

// copyFile copies the regular file at src to dst with perm.
func copyFile(src, dst string, perm fs.FileMode) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, perm) //nolint:gosec // dst is below the scratch directory, built from paths the walk found
}

// writeRepositories writes a Helm repositories.yaml at path with one entry
// per URL. Each entry is named after a hash of the URL, the way `helm
// dependency update` names the repositories that it adds for itself.
func writeRepositories(path string, urls []string) error {
	file := repo.NewFile()
	for _, url := range urls {
		file.Update(&repo.Entry{Name: fmt.Sprintf("%x", sha256.Sum256([]byte(url))), URL: url})
	}
	return file.WriteFile(path, 0o644)
}

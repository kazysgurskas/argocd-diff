// Package helm pulls charts and renders them with the Helm SDK, as
// `helm pull` and `helm template` would.
package helm

import (
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Masterminds/semver/v3"
	"helm.sh/helm/v4/pkg/action"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/registry"
)

// Charts pulls charts into a directory that keeps them between runs, as
// Pull does, and remembers every pull it made: each chart, version range
// included, is pulled once, however many Applications name it, so that
// they all get the same chart. A Charts is safe for concurrent use; a pull
// that others wait for is made once.
type Charts struct {
	dir string

	mu    sync.Mutex
	pulls map[chartRef]*chartPull
}

// chartRef names a chart as an Application does.
type chartRef struct {
	repoURL, name, version string
}

// chartPull is one pull that a Charts made, or is making.
type chartPull struct {
	once sync.Once
	path string
	err  error
}

// NewCharts returns a Charts that keeps charts in dir.
func NewCharts(dir string) *Charts {
	return &Charts{dir: dir, pulls: map[chartRef]*chartPull{}}
}

// Pull returns the directory of chart name at version from repoURL, from
// the pull this Charts already made of it or from a new one, which Pull
// describes.
func (c *Charts) Pull(repoURL, name, version string) (string, error) {
	ref := chartRef{repoURL: repoURL, name: name, version: version}
	c.mu.Lock()
	p, ok := c.pulls[ref]
	if !ok {
		p = &chartPull{}
		c.pulls[ref] = p
	}
	c.mu.Unlock()
	p.once.Do(func() { p.path, p.err = Pull(c.dir, repoURL, name, version) })
	return p.path, p.err
}

// Pull returns the directory of chart name at version from repoURL, kept
// in chartsDir/<repository>/<name>/<version>, where repositoryDir names
// the repository. repoURL is an HTTP(S) chart repository or an OCI registry
// path, with or without the oci:// scheme.
//
// A chart at an exact version that is already kept is not downloaded
// again. A version range, or no version, which means the latest, is
// resolved on every call, as ArgoCD resolves it, and the chart is kept
// under the version it resolves to. Pulls of one chart may run at the
// same time, in this process or in others: the first to finish keeps it.
func Pull(chartsDir, repoURL, name, version string) (string, error) {
	repository, err := repositoryDir(repoURL)
	if err != nil {
		return "", err
	}
	if !isPathElement(name) {
		return "", fmt.Errorf("chart name %q is not a single path element", name)
	}
	dir := filepath.Join(chartsDir, repository, name)
	exact := isExactVersion(version)
	if exact {
		path := filepath.Join(dir, version)
		if _, err := os.Stat(path); err == nil {
			slog.Info("chart already pulled", "chart", name, "version", version, "path", path)
			return path, nil
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	// Helm unpacks into a scratch directory beside the destination, and the
	// chart is then renamed into place. Unpacking straight into dir would
	// leave an empty directory named after the archive next to the chart
	// when the chart comes from an http(s) repository.
	scratch, err := os.MkdirTemp(dir, ".pull-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	untarDir, err := filepath.Abs(scratch)
	if err != nil {
		return "", err
	}

	settings := cli.New()
	// Helm keeps every chart it downloads in a content cache. Charts pulled
	// here are kept in chartsDir instead, so the cache is scratch.
	settings.ContentCache = filepath.Join(untarDir, "content")
	registryClient, err := newRegistryClient(settings)
	if err != nil {
		return "", err
	}
	pull := action.NewPull(action.WithConfig(action.NewConfiguration()))
	pull.SetRegistryClient(registryClient)
	pull.Settings = settings
	pull.Version = version
	pull.Untar = true
	pull.UntarDir = untarDir

	ref := name
	if isOCI(repoURL) {
		ref = "oci://" + strings.TrimPrefix(repoURL, "oci://") + "/" + name
	} else {
		pull.RepoURL = repoURL
	}
	slog.Info("pulling chart", "repo", repoURL, "chart", name, "version", version)
	if _, err := pull.Run(ref); err != nil {
		return "", fmt.Errorf("pull %s %s from %s: %w", name, version, repoURL, err)
	}
	pulled := filepath.Join(scratch, name)
	resolved := version
	if !exact {
		metadata, err := chartutil.LoadChartfile(filepath.Join(pulled, "Chart.yaml"))
		if err != nil {
			return "", fmt.Errorf("read the version of %s: %w", name, err)
		}
		resolved = metadata.Version
		if !isPathElement(resolved) {
			return "", fmt.Errorf("chart %s has version %q, which is not a single path element", name, resolved)
		}
		slog.Info("resolved chart version", "chart", name, "version", version, "resolved", resolved)
	}
	path := filepath.Join(dir, resolved)
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	if err := os.Rename(pulled, path); err != nil {
		if _, statErr := os.Stat(path); statErr == nil {
			return path, nil
		}
		return "", fmt.Errorf("move %s into place: %w", name, err)
	}
	return path, nil
}

// repositoryDir is the directory, relative to the charts directory, that
// charts from repoURL are kept in: the scheme, oci for a registry, then the
// host and the path, so that no two repositories share it. A colon before
// a port becomes an underscore. A repository whose path would leave that
// directory is refused.
func repositoryDir(repoURL string) (string, error) {
	scheme, rest := "oci", strings.TrimPrefix(repoURL, "oci://")
	if !isOCI(repoURL) {
		u, err := url.Parse(repoURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return "", fmt.Errorf("chart repository %q is neither an http(s) URL nor an OCI registry", repoURL)
		}
		scheme, rest = u.Scheme, u.Host+u.Path
	}
	elements := []string{scheme}
	for _, element := range strings.Split(strings.ReplaceAll(rest, ":", "_"), "/") {
		if element == "" {
			continue
		}
		if !isPathElement(element) {
			return "", fmt.Errorf("chart repository %q has a path that leaves its directory", repoURL)
		}
		elements = append(elements, element)
	}
	return filepath.Join(elements...), nil
}

// isPathElement reports whether s can name one directory: it is neither
// empty, . nor .., and holds no path separator.
func isPathElement(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\`)
}

// isExactVersion reports whether version names one chart version, X.Y.Z
// with an optional leading v, rather than a range or the latest.
func isExactVersion(version string) bool {
	_, err := semver.StrictNewVersion(strings.TrimPrefix(version, "v"))
	return err == nil
}

// isOCI reports whether repoURL names an OCI registry: an oci:// URL, or a
// bare host and path such as ghcr.io/org/charts, which is how ArgoCD
// records registries.
func isOCI(repoURL string) bool {
	if strings.HasPrefix(repoURL, "oci://") {
		return true
	}
	if strings.HasPrefix(repoURL, "https://") || strings.HasPrefix(repoURL, "http://") {
		return false
	}
	host, _, _ := strings.Cut(repoURL, "/")
	return strings.Contains(host, ".")
}

// newRegistryClient returns a client for OCI registries that logs in with
// the credentials `helm registry login` stores, as the helm command does.
func newRegistryClient(settings *cli.EnvSettings) (*registry.Client, error) {
	client, err := registry.NewClient(
		registry.ClientOptEnableCache(true),
		registry.ClientOptWriter(io.Discard),
		registry.ClientOptCredentialsFile(settings.RegistryConfig),
	)
	if err != nil {
		return nil, fmt.Errorf("create registry client: %w", err)
	}
	return client, nil
}

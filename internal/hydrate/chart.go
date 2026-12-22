package hydrate

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kazysgurskas/argocd-diff/internal/application"
	"github.com/kazysgurskas/argocd-diff/internal/helm"
)

// renderChart templates the source's Helm chart as release in namespace. A
// source that sets chart has its chart pulled from the Helm repository. A
// chart at a path is read from the checkout at opts.Root. When one of its
// dependencies is missing, the chart is built in a scratch copy, so that
// nothing is written into the checkout. Value files and file parameters
// are resolved with refs, which are the Application's ref sources, and
// with checkout, which is what is known about the checkout's repository.
// The source's values, valuesObject and parameters are passed to Helm the
// way ArgoCD passes them to `helm template`.
func renderChart(source *application.Source, refs map[string]*application.Source, checkout checkoutRepo, release, namespace string, opts Options) (string, error) {
	var chartDir, path string
	var err error
	if source.IsChart() {
		if opts.Charts == nil {
			return "", fmt.Errorf("chart %s from %s: nothing to pull it with, Options.Charts is nil", source.Chart, source.RepoURL)
		}
		path, err = opts.Charts.Pull(source.RepoURL, source.Chart, source.TargetRevision)
		chartDir = path
	} else {
		chartDir = filepath.Join(opts.Root, source.Path)
		var scratch string
		if scratch, err = os.MkdirTemp("", "argocd-diff-chart-"); err != nil {
			return "", err
		}
		defer func() { _ = os.RemoveAll(scratch) }()
		path, err = helm.BuildDependencies(chartDir, scratch)
	}
	if err != nil {
		return "", err
	}
	// Value files are resolved against the chart in the checkout, not a
	// scratch copy of it, because they may point outside the chart.
	files, err := valueFiles(source, chartDir, refs, checkout, opts)
	if err != nil {
		return "", err
	}
	render := helm.RenderOptions{
		Release: release, Namespace: namespace, ValueFiles: files,
		KubeVersion: opts.KubeVersion, APIVersions: opts.APIVersions,
	}
	if settings := source.Helm; settings != nil {
		render.SkipCRDs, render.SkipTests = settings.SkipCRDs, settings.SkipTests
		render.SkipSchemaValidation = settings.SkipSchemaValidation
		// A source's own namespace takes the place of the destination's, as
		// in ArgoCD.
		if settings.Namespace != "" {
			render.Namespace = settings.Namespace
		}
		// A source's own versions replace the cluster's, as in ArgoCD.
		if settings.KubeVersion != "" {
			render.KubeVersion = settings.KubeVersion
		}
		if len(settings.APIVersions) > 0 {
			render.APIVersions = settings.APIVersions
		}
		if render.Values, err = settings.ValuesYAML(); err != nil {
			return "", err
		}
		for _, parameter := range settings.Parameters {
			pair := parameter.Name + "=" + escapeSetValue(parameter.Value)
			if parameter.ForceString {
				render.SetString = append(render.SetString, pair)
			} else {
				render.Set = append(render.Set, pair)
			}
		}
		for _, parameter := range settings.FileParameters {
			file, err := valueFilePath(parameter.Path, chartDir, refs, checkout, opts)
			if err != nil {
				return "", fmt.Errorf("fileParameters entry %s %w: %w", parameter.Name, errUnrenderable, err)
			}
			render.SetFile = append(render.SetFile, parameter.Name+"="+escapeSetValue(file))
		}
	}
	return helm.Render(path, render)
}

// valueFiles resolves the source's valueFiles entries with valueFilePath
// and returns the files to pass to Helm, in order. Every file must exist.
// When the source sets ignoreMissingValueFiles, a missing file is dropped
// instead, as ArgoCD does.
func valueFiles(source *application.Source, chartDir string, refs map[string]*application.Source, checkout checkoutRepo, opts Options) ([]string, error) {
	ignoreMissing := source.Helm != nil && source.Helm.IgnoreMissingValueFiles
	var paths []string
	for _, file := range source.ValueFiles() {
		path, err := valueFilePath(file, chartDir, refs, checkout, opts)
		if err != nil {
			return nil, fmt.Errorf("valueFiles entry %s %w: %w", file, errUnrenderable, err)
		}
		if _, err := os.Stat(path); err != nil {
			if ignoreMissing && errors.Is(err, fs.ErrNotExist) {
				slog.Info("skipping missing values file", "entry", file, "path", path)
				continue
			}
			return nil, fmt.Errorf("valueFiles entry %s: %w", file, err)
		}
		paths = append(paths, path)
	}
	return paths, nil
}

// valueFilePath resolves a valueFiles entry, or the path of a
// fileParameters entry, the way ArgoCD does. An entry without a $ prefix
// is relative to chartDir. That is the chart's directory in the checkout,
// or the pulled chart itself for a chart from a Helm repository. An entry
// $<ref>/<file> refers to the source in refs that has that ref. Its <file>
// is relative to the root of that source's repository, which refSourceRoot
// finds. An error means the entry cannot be resolved.
func valueFilePath(entry, chartDir string, refs map[string]*application.Source, checkout checkoutRepo, opts Options) (string, error) {
	if !strings.HasPrefix(entry, "$") {
		return filepath.Join(chartDir, entry), nil
	}
	ref, rest, _ := strings.Cut(entry, "/")
	refSource, ok := refs[ref]
	switch {
	case !ok:
		return "", fmt.Errorf("no source has ref %q (refs: %s)",
			strings.TrimPrefix(ref, "$"), strings.Join(slices.Sorted(maps.Keys(refs)), ", "))
	case rest == "":
		return "", errors.New("no file follows the ref")
	}
	root, err := refSourceRoot(refSource, checkout, opts)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, rest), nil
}

// escapeSetValue escapes the commas in value, as ArgoCD does. A --set flag
// would otherwise read them as separators between name=value pairs. A
// comma that is already escaped is kept, and a {a,b} list is left as it
// is.
func escapeSetValue(value string) string {
	if strings.HasPrefix(value, "{") && strings.HasSuffix(value, "}") {
		return value
	}
	var escaped strings.Builder
	var previous rune
	for _, r := range value {
		if r == ',' && previous != '\\' {
			escaped.WriteString(`\,`)
		} else {
			escaped.WriteRune(r)
		}
		previous = r
	}
	return escaped.String()
}

// refSourceRoot returns the root of the repository whose files source
// provides through its ref. That is the directory that opts.RefRepos has
// for the repository. Otherwise it is opts.Root when the repository is the
// checkout's, and an error when it is not.
func refSourceRoot(source *application.Source, checkout checkoutRepo, opts Options) (string, error) {
	for url, dir := range opts.RefRepos {
		if application.SameRepoURL(url, source.RepoURL) {
			return dir, nil
		}
	}
	switch {
	case checkout.ambiguous:
		return "", fmt.Errorf("%w; pass --repo-url", application.ErrAmbiguousCheckout)
	case !application.SameRepoURL(source.RepoURL, checkout.url):
		return "", fmt.Errorf("ref %q names repository %s, which is not the checkout's %s", source.Ref, source.RepoURL, checkout.url)
	}
	return opts.Root, nil
}

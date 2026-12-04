package helm

import (
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/strvals"
)

// DefaultKubeVersion is the Kubernetes version charts are rendered for
// unless the caller says otherwise.
const DefaultKubeVersion = "1.35.6"

// RenderOptions describe the release a chart is rendered as.
type RenderOptions struct {
	// Release is the release name.
	Release string
	// Namespace is the namespace the release is installed in.
	Namespace string
	// KubeVersion is the Kubernetes version to render for, as X.Y.Z with
	// or without a leading v.
	KubeVersion string
	// ValueFiles are merged in order, so that later files win.
	ValueFiles []string
	// Values is YAML merged over the value files, as ArgoCD merges
	// helm.values or helm.valuesObject.
	Values string
	// Set, SetString and SetFile are name=value pairs, as the --set,
	// --set-string and --set-file flags of `helm template` take them. They
	// are applied after Values, in that order.
	Set, SetString, SetFile []string
	// SkipCRDs leaves out the chart's crds/ directory, as ArgoCD does for a
	// source that sets helm.skipCrds.
	SkipCRDs bool
	// SkipTests leaves out test hooks, as `helm template --skip-tests` does.
	SkipTests bool
}

// Render templates the chart at chartPath and returns the manifest stream
// that `helm template --include-crds` prints: the chart's resources, then
// its hooks, each hook headed by a "# Source:" comment.
func Render(chartPath string, opts RenderOptions) (string, error) {
	kube, err := chartutil.ParseKubeVersion(opts.KubeVersion)
	if err != nil {
		return "", fmt.Errorf("kubernetes version %q is not of the form X.Y.Z: %w", opts.KubeVersion, err)
	}
	chart, err := loader.Load(chartPath)
	if err != nil {
		return "", fmt.Errorf("load chart %s: %w", chartPath, err)
	}
	if constraint := chart.Metadata.KubeVersion; constraint != "" && !chartutil.IsCompatibleRange(constraint, kube.Version) {
		return "", fmt.Errorf("chart %s requires kubernetes %s, rendering for %s; pass --kube-version", chart.Name(), constraint, kube.Version)
	}
	values, err := opts.values()
	if err != nil {
		return "", err
	}

	install := action.NewInstall(new(action.Configuration))
	install.DryRun = true
	install.ClientOnly = true
	install.IncludeCRDs = !opts.SkipCRDs
	install.ReleaseName = opts.Release
	install.Namespace = opts.Namespace
	install.KubeVersion = kube
	slog.Info("rendering chart", "chart", chart.Name(), "version", chart.Metadata.Version,
		"release", opts.Release, "namespace", opts.Namespace, "kube_version", kube.Version)
	rel, err := install.Run(chart, values)
	if err != nil {
		return "", fmt.Errorf("render chart %s: %w", chart.Name(), err)
	}

	// Helm keeps hooks out of the release manifest. `helm template`, which
	// ArgoCD runs, prints them after it, and ArgoCD applies them as its own
	// hooks.
	var stream strings.Builder
	stream.WriteString(strings.TrimSpace(rel.Manifest))
	for _, hook := range rel.Hooks {
		if opts.SkipTests && isTestHook(hook) {
			continue
		}
		fmt.Fprintf(&stream, "\n---\n# Source: %s\n%s", hook.Path, strings.TrimSpace(hook.Manifest))
	}
	return stream.String(), nil
}

// isTestHook reports whether hook runs on `helm test`.
func isTestHook(hook *release.Hook) bool {
	return slices.Contains(hook.Events, release.HookTest)
}

// values merges the values opts sets in the order `helm template` applies
// them: the value files, then Values, then the --set, --set-string and
// --set-file pairs.
func (opts RenderOptions) values() (map[string]any, error) {
	values := map[string]any{}
	for _, file := range opts.ValueFiles {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		fileValues, err := parseValues(data)
		if err != nil {
			return nil, fmt.Errorf("parse values file %s: %w", file, err)
		}
		mergeValues(values, fileValues)
	}
	inline, err := parseValues([]byte(opts.Values))
	if err != nil {
		return nil, fmt.Errorf("parse helm values: %w", err)
	}
	mergeValues(values, inline)
	for _, pair := range opts.Set {
		if err := strvals.ParseInto(pair, values); err != nil {
			return nil, fmt.Errorf("parse --set %s: %w", pair, err)
		}
	}
	for _, pair := range opts.SetString {
		if err := strvals.ParseIntoString(pair, values); err != nil {
			return nil, fmt.Errorf("parse --set-string %s: %w", pair, err)
		}
	}
	readFile := func(path []rune) (any, error) {
		data, err := os.ReadFile(string(path))
		return string(data), err
	}
	for _, pair := range opts.SetFile {
		if err := strvals.ParseIntoFile(pair, values, readFile); err != nil {
			return nil, fmt.Errorf("parse --set-file %s: %w", pair, err)
		}
	}
	return values, nil
}

// parseValues parses YAML values. It uses yaml.v3 rather than Helm's own
// parser, which turns every number into a float64, so that large integers
// render as they are written.
func parseValues(data []byte) (map[string]any, error) {
	values := map[string]any{}
	if err := yaml.Unmarshal(data, &values); err != nil {
		return nil, err
	}
	return values, nil
}

// mergeValues merges src into dst, map by map, with src winning where both
// set a key.
func mergeValues(dst, src map[string]any) {
	for k, v := range src {
		if dstMap, ok := dst[k].(map[string]any); ok {
			if srcMap, ok := v.(map[string]any); ok {
				mergeValues(dstMap, srcMap)
				continue
			}
		}
		dst[k] = v
	}
}

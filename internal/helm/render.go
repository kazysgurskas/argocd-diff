package helm

import (
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	"helm.sh/helm/v4/pkg/cli/values"
	release "helm.sh/helm/v4/pkg/release/v1"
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
	// Values is YAML that is read as one more value file after ValueFiles,
	// which is how ArgoCD passes helm.values or helm.valuesObject.
	Values string
	// Set, SetString and SetFile are name=value pairs in the form that the
	// --set, --set-string and --set-file flags of `helm template` take.
	// They are applied after the value files, in that order.
	Set, SetString, SetFile []string
	// APIVersions are added to the Kubernetes API versions that Helm knows,
	// as `helm template --api-versions` does, so that a chart's
	// .Capabilities.APIVersions.Has finds them. Each is group/version or
	// group/version/Kind.
	APIVersions []string
	// SkipCRDs leaves out the chart's crds/ directory, as ArgoCD does for a
	// source that sets helm.skipCrds.
	SkipCRDs bool
	// SkipTests leaves out test hooks, as `helm template --skip-tests` does.
	SkipTests bool
	// SkipSchemaValidation renders the chart without checking the values
	// against its values.schema.json file, as `helm template
	// --skip-schema-validation` does.
	SkipSchemaValidation bool
}

// Render templates the chart at chartPath and returns the manifest stream
// that `helm template --include-crds` prints: the chart's resources, then
// its hooks, each hook headed by a "# Source:" comment.
func Render(chartPath string, opts RenderOptions) (string, error) {
	kube, err := common.ParseKubeVersion(opts.KubeVersion)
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
	merged, err := opts.mergeValues()
	if err != nil {
		return "", err
	}

	// `helm template` runs the install action with the same settings.
	install := action.NewInstall(action.NewConfiguration())
	install.DryRunStrategy = action.DryRunClient
	install.Replace = true
	install.IncludeCRDs = !opts.SkipCRDs
	install.ReleaseName = opts.Release
	install.Namespace = opts.Namespace
	install.SkipSchemaValidation = opts.SkipSchemaValidation
	install.KubeVersion = kube
	install.APIVersions = common.VersionSet(opts.APIVersions)
	slog.Info("rendering chart", "chart", chart.Name(), "version", chart.Metadata.Version,
		"release", opts.Release, "namespace", opts.Namespace, "kube_version", kube.Version)
	released, err := install.Run(chart, merged)
	if err != nil {
		return "", fmt.Errorf("render chart %s: %w", chart.Name(), err)
	}
	rel, ok := released.(*release.Release)
	if !ok {
		return "", fmt.Errorf("render chart %s: unexpected release type %T", chart.Name(), released)
	}

	// Helm does not put hooks in the release manifest. `helm template`,
	// which ArgoCD runs, prints them after the manifest, and ArgoCD applies
	// them as its own hooks.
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

// mergeValues merges the values that opts sets the way `helm template`
// does, with Helm's own parser: first the value files and Values, in
// order, then the --set, --set-string and --set-file pairs.
func (opts RenderOptions) mergeValues() (map[string]any, error) {
	files := opts.ValueFiles
	if opts.Values != "" {
		inline, err := os.CreateTemp("", "argocd-diff-values-*.yaml")
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.Remove(inline.Name()) }()
		_, err = inline.WriteString(opts.Values)
		if closeErr := inline.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return nil, fmt.Errorf("write helm values: %w", err)
		}
		files = append(slices.Clip(files), inline.Name())
	}
	options := values.Options{ValueFiles: files, Values: opts.Set, StringValues: opts.SetString, FileValues: opts.SetFile}
	return options.MergeValues(nil)
}

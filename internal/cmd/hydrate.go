package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"

	"github.com/kazysgurskas/argocd-diff/internal/application"
	"github.com/kazysgurskas/argocd-diff/internal/helm"
	"github.com/kazysgurskas/argocd-diff/internal/hydrate"
	"github.com/kazysgurskas/argocd-diff/internal/kustomize"
)

// defaultChartsDir is where pulled charts are cached unless --charts-dir
// sets another directory.
const defaultChartsDir = "cache"

// renderFlags are the flags both commands take to render Applications.
type renderFlags struct {
	kubeVersion           string
	apiVersions           []string
	chartsDir             string
	repoURL               string
	refRepos              []string
	kustomizeBuildOptions string
	skipUnrenderable      bool
}

// addRenderFlags binds the rendering flags to cmd.
func addRenderFlags(cmd *cobra.Command, r *renderFlags) {
	f := cmd.Flags()
	f.StringVar(&r.kubeVersion, "kube-version", helm.DefaultKubeVersion, "Kubernetes version to render Helm charts for")
	f.StringSliceVar(&r.apiVersions, "api-versions", nil,
		"API versions the clusters serve beyond Kubernetes' own, as group/version or group/version/Kind, which charts see in .Capabilities.APIVersions; may be repeated or comma-separated")
	f.StringVar(&r.chartsDir, "charts-dir", defaultChartsDir, "Directory pulled Helm charts are kept in between runs")
	f.StringVar(&r.repoURL, "repo-url", "",
		"URL of the repository the checkout is of, which tells $<ref>/ value files and paths from other repositories apart (default: the repository the Application's ref sources name)")
	f.StringArrayVar(&r.refRepos, "ref-repo", nil,
		"Checkout of another repository to read $<ref>/ value files from, as `<url>=<dir>`: a ref source from <url> lends the files in <dir> and is not counted when the checkout's repository is worked out, so <url> cannot also be --repo-url; may be repeated")
	f.StringVar(&r.kustomizeBuildOptions, "kustomize-build-options", "",
		"Flags for kustomize build, as argocd-cm's kustomize.buildOptions: --enable-helm (runs the helm binary), --helm-command <binary>, --load-restrictor LoadRestrictionsNone or LoadRestrictionsRootOnly")
	f.BoolVar(&r.skipUnrenderable, "skip-unrenderable", false,
		"Skip sources ArgoCD would reject, or that can't be placed in the checkout, with a warning instead of failing; plugin sources are always skipped")
}

// options turns the rendering flags into hydrate options. It rejects a
// repository that is given to both --repo-url and --ref-repo, because the
// checkout's repository cannot also be another repository.
func (r *renderFlags) options() (hydrate.Options, error) {
	build, err := kustomize.ParseBuildOptions(r.kustomizeBuildOptions)
	if err != nil {
		return hydrate.Options{}, fmt.Errorf("--kustomize-build-options: %w", err)
	}
	refRepos, err := parseRefRepos(r.refRepos)
	if err != nil {
		return hydrate.Options{}, fmt.Errorf("--ref-repo: %w", err)
	}
	for url := range refRepos {
		if r.repoURL != "" && application.SameRepoURL(url, r.repoURL) {
			return hydrate.Options{}, fmt.Errorf("--ref-repo and --repo-url both name %s; --ref-repo is for repositories other than the checkout's", url)
		}
	}
	return hydrate.Options{
		Charts:           helm.NewCharts(r.chartsDir),
		KubeVersion:      r.kubeVersion,
		APIVersions:      r.apiVersions,
		RepoURL:          r.repoURL,
		RefRepos:         refRepos,
		Kustomize:        build,
		SkipUnrenderable: r.skipUnrenderable,
	}, nil
}

// parseRefRepos turns --ref-repo values, each <url>=<dir>, into a map from
// each repository to the directory that holds its checkout. It rejects a
// value of another form, a <dir> that is not a directory, and a repository
// given twice, because it is then unknown which of the two directories to
// read.
func parseRefRepos(values []string) (map[string]string, error) {
	refRepos := make(map[string]string, len(values))
	for _, value := range values {
		url, dir, ok := strings.Cut(value, "=")
		if !ok || url == "" || dir == "" {
			return nil, fmt.Errorf("%q is not of the form <url>=<dir>", value)
		}
		for given := range refRepos {
			if application.SameRepoURL(given, url) {
				return nil, fmt.Errorf("%s and %s name the same repository", given, url)
			}
		}
		info, err := os.Stat(dir)
		if err != nil {
			return nil, fmt.Errorf("checkout of %s: %w", url, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("checkout of %s: %s is not a directory", url, dir)
		}
		refRepos[url] = dir
	}
	return refRepos, nil
}

type hydrateOptions struct {
	applications string
	renderedDir  string
	renderFlags
}

func newHydrateCommand() *cobra.Command {
	o := &hydrateOptions{}
	cmd := &cobra.Command{
		Use:   "hydrate",
		Short: "Render ArgoCD applications into Kubernetes manifests",
		Long: `Render the ArgoCD Applications of one checkout into the Kubernetes manifests
they would deploy. No ArgoCD instance is needed.

Helm charts are pulled from their repository, or read from the checkout,
and templated. Directories of plain manifests are read as they are.
Kustomizations are built. Plugin sources are skipped with a warning. Secret
values are redacted.

Source paths in the Applications are relative to the working directory, so
run it from the checkout. So are $<ref>/ paths in valueFiles, unless the
ref source's repository is given with --ref-repo. Each application is
written to <rendered-dir>/<application>/<namespace>/<Kind>/<name>.yaml, or
to <rendered-dir>/<application>/<Kind>/<name>.yaml for a cluster-scoped
object. Objects that would share a file are set apart by their API group
after the kind, or by a number after the name. An object an application
renders more than once is written once, from its last copy, as ArgoCD keeps
it.`,
		Example: `  argocd-diff hydrate
  argocd-diff hydrate --applications manifests/applications.yaml --rendered-dir rendered --kube-version 1.35.6`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return runHydrate(o)
		},
	}
	addHydrateFlags(cmd, o)
	return cmd
}

func addHydrateFlags(cmd *cobra.Command, o *hydrateOptions) {
	f := cmd.Flags()
	f.SortFlags = false
	f.StringVar(&o.applications, "applications", "applications.yaml", "ArgoCD Application file to render")
	f.StringVar(&o.renderedDir, "rendered-dir", "rendered", "Directory to write the rendered manifests to")
	addRenderFlags(cmd, &o.renderFlags)

	// The 1.0 name; deprecated, so it still works, warns, and is hidden.
	f.StringVar(&o.renderedDir, "output", "rendered", "")
	_ = f.MarkDeprecated("output", "use --rendered-dir")
}

func runHydrate(o *hydrateOptions) error {
	opts, err := o.options()
	if err != nil {
		return err
	}
	_, _, err = hydrateTree(o.applications, o.renderedDir, opts)
	return err
}

// renderWarnings are the problems hydrateTree found that are not failures:
// the sources it skipped and the objects rendered more than once.
type renderWarnings struct {
	skipped  []hydrate.SkippedSource
	repeated []hydrate.RepeatedResource
}

// hydrateTree renders every Application in the file at applications and
// writes each manifest to out/<application>/<manifest path>. It renders
// Applications in parallel. Applications with the same name share a
// directory, so they are rendered one after another, in order. It returns
// the Applications it read and its warnings, in the order of the file. It
// also logs the warnings.
func hydrateTree(applications, out string, opts hydrate.Options) ([]application.Application, renderWarnings, error) {
	var warnings renderWarnings
	apps, err := application.Load(applications)
	if err != nil {
		return nil, warnings, fmt.Errorf("load applications: %w", err)
	}
	slog.Info("loaded applications", "path", applications, "count", len(apps))
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, warnings, err
	}

	groups := groupByName(apps)
	rendered := make([][]hydrate.Rendered, len(groups))
	g, ctx := errgroup.WithContext(context.Background())
	g.SetLimit(runtime.GOMAXPROCS(0))
	for i, group := range groups {
		g.Go(func() error {
			for _, app := range group {
				if err := ctx.Err(); err != nil {
					return err
				}
				r, err := hydrateApplication(app, out, opts)
				if err != nil {
					return err
				}
				rendered[i] = append(rendered[i], r)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, warnings, err
	}
	for _, group := range rendered {
		for _, r := range group {
			warnings.skipped = append(warnings.skipped, r.Skipped...)
			warnings.repeated = append(warnings.repeated, r.Repeated...)
		}
	}
	return apps, warnings, nil
}

// groupByName groups apps by name, keeping the order of the file for both
// the groups and the Applications within each.
func groupByName(apps []application.Application) [][]application.Application {
	var groups [][]application.Application
	index := map[string]int{}
	for _, app := range apps {
		i, ok := index[app.Metadata.Name]
		if !ok {
			i = len(groups)
			index[app.Metadata.Name] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], app)
	}
	return groups
}

// hydrateApplication renders app, logs its warnings and writes its
// manifests to out/<application>/<manifest path>.
func hydrateApplication(app application.Application, out string, opts hydrate.Options) (hydrate.Rendered, error) {
	if err := app.Validate(); err != nil {
		return hydrate.Rendered{}, err
	}
	name := app.Metadata.Name
	slog.Info("hydrating application", "application", name)
	dir := filepath.Join(out, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return hydrate.Rendered{}, err
	}
	rendered, err := hydrate.Render(app, opts)
	if err != nil {
		return hydrate.Rendered{}, fmt.Errorf("hydrate %s: %w", name, err)
	}
	for _, s := range rendered.Skipped {
		slog.Warn("source not rendered", "application", s.Application, "source", s.Source, "reason", s.Reason)
	}
	for _, r := range rendered.Repeated {
		slog.Warn("resource rendered more than once, keeping the last copy", "application", r.Application, "path", r.Path, "count", r.Count)
	}
	if len(rendered.Manifests) == 0 {
		slog.Warn("no manifests rendered", "application", name)
		return rendered, nil
	}
	for _, m := range rendered.Manifests {
		path := filepath.Join(dir, m.Path())
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return hydrate.Rendered{}, err
		}
		if err := os.WriteFile(path, []byte(m.Content), 0o644); err != nil {
			return hydrate.Rendered{}, err
		}
	}
	slog.Info("wrote manifests", "application", name, "count", len(rendered.Manifests))
	return rendered, nil
}

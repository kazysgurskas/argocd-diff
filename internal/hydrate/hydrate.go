// Package hydrate renders ArgoCD Applications into the Kubernetes manifests
// they would deploy. Helm charts are pulled from their repository, or read
// from the checkout, and templated. Directories of manifests are read as
// they are. Kustomizations are built. Plugin sources are skipped with a
// warning. Secret values are redacted.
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

	"github.com/kazysgurskas/argocd-diff/internal/application"
	"github.com/kazysgurskas/argocd-diff/internal/helm"
	"github.com/kazysgurskas/argocd-diff/internal/kustomize"
)

// Options tune a render.
type Options struct {
	// Root is the checkout of the GitOps repository. Source paths are
	// relative to it, and so are $<ref>/ value files, except the ones read
	// from RefRepos. Empty means the working directory.
	Root string
	// RepoURL is the checkout's repository. It decides which $<ref>/ value
	// files and which paths are in the checkout, and which belong to
	// another repository. Empty means the repository that the Application's
	// ref sources use, not counting the ref sources from RefRepos.
	RepoURL string
	// RefRepos maps the URL of another repository to a directory that holds
	// a checkout of it. The $<ref>/ value files of a ref source from that
	// repository are read from the directory. RepoURL must not be among the
	// keys, and no two keys may be the same repository according to
	// application.SameRepoURL.
	RefRepos map[string]string
	// Charts pulls the charts that sources refer to from Helm repositories.
	// Renders that use the same Charts share its pulls.
	Charts *helm.Charts
	// KubeVersion is the Kubernetes version that charts are rendered for,
	// unless a source sets its own. ArgoCD renders for the version of the
	// destination cluster.
	KubeVersion string
	// APIVersions are the API versions that charts see in addition to the
	// ones built into Kubernetes, unless a source sets its own. ArgoCD
	// passes the ones that the destination cluster serves.
	APIVersions []string
	// RedactionKey is the key of the HMAC that replaces each Secret value.
	// A value that differs between two renders made with the same key shows
	// as changed. When it is empty, every value becomes ***REDACTED***.
	RedactionKey []byte
	// Kustomize carries the `kustomize build` flags for Kustomize sources.
	Kustomize kustomize.BuildOptions
	// SkipUnrenderable logs and skips a source instead of failing the render
	// when ArgoCD would reject the source, when its $<ref>/ value files
	// cannot be resolved, or when it is unknown whether its path is in the
	// checkout. A source that fails to render still fails the render.
	SkipUnrenderable bool
}

// errUnrenderable marks an error in how a source is defined, as opposed to
// a failure to render it. Options.SkipUnrenderable skips the former.
var errUnrenderable = errors.New("cannot be rendered")

// checkoutRepo is what is known about the repository that is checked out
// at Options.Root.
type checkoutRepo struct {
	// url is the repository. It is empty when the repository is unknown,
	// which is when the Application has no ref source outside
	// Options.RefRepos. Every path source is then read from the checkout.
	url string
	// ambiguous means the Application's ref sources outside
	// Options.RefRepos use different repositories and none of them has the
	// ref values, so the checkout could be any of them. Setting
	// Options.RepoURL resolves it.
	ambiguous bool
}

// SkippedSource is a source that Render skipped, in whole or in part, so
// some of what it would render is missing.
type SkippedSource struct {
	// Application is the name of the Application the source belongs to.
	Application string
	// Source describes the source, as application.Source.String does. It
	// is empty when the whole Application was skipped.
	Source string
	// Reason says why the source was skipped.
	Reason string
}

// RepeatedResource is an object that an Application renders more than
// once. Render keeps the last copy, as ArgoCD does.
type RepeatedResource struct {
	// Application is the name of the Application that renders the object.
	Application string
	// Path is the path of the kept copy below the Application's directory,
	// with forward slashes.
	Path string
	// Count is how many times the Application renders the object.
	Count int
}

// Rendered is the result of rendering an Application.
type Rendered struct {
	// Manifests are the objects the Application renders, in source order,
	// each with a path of its own.
	Manifests []Manifest
	// Skipped are the sources that Render skipped.
	Skipped []SkippedSource
	// Repeated are the objects rendered more than once.
	Repeated []RepeatedResource
}

// Render renders every source of app into the manifests it would deploy.
// It also reports which sources it skipped and which objects it found more
// than once.
//
// A source that only provides files to other sources through its ref
// renders nothing. A source that sets chart has its chart pulled from the
// Helm repository. Every other source is a path in the checkout at
// opts.Root. The checkout belongs to one repository: opts.RepoURL when set,
// otherwise the repository that the Application's ref sources use. A ref
// source from a repository in opts.RefRepos is not counted, because that
// repository is not the checkout's. A path in another repository is not in
// the checkout, so that source is skipped. When the counted ref sources
// use different repositories and none of them has the ref values, the
// checkout's repository is unknown, so a path source cannot be rendered
// until opts.RepoURL is set.
//
// The kind of a path source is decided as in ArgoCD. A helm block or a
// Chart.yaml makes it a Helm chart. A kustomize block or a kustomization
// file makes it a kustomization. A directory block, or none of these,
// makes it a directory of manifests. A plugin block makes it a plugin
// source, which is not rendered here, so it is skipped.
//
// A source that ArgoCD would reject, or whose $<ref>/ value files cannot
// be resolved, fails the render. With opts.SkipUnrenderable it is skipped
// instead, and so is an Application whose sources share a ref. A source
// that fails to render always fails the render.
//
// When an object is rendered more than once, by one source or by several,
// only its last copy is kept, as ArgoCD does. Different objects that would
// be written to the same path get paths of their own, as Manifest.Path
// describes.
//
// An ApplicationSet is not expanded into individual Applications. It is
// skipped.
func Render(app application.Application, opts Options) (Rendered, error) {
	name := app.Metadata.Name
	if app.IsSet() {
		return Rendered{Skipped: []SkippedSource{{Application: name, Reason: "it is an ApplicationSet, which is not expanded into Applications"}}}, nil
	}
	refs, err := app.RefSources()
	if err != nil {
		if !opts.SkipUnrenderable {
			return Rendered{}, err
		}
		return Rendered{Skipped: []SkippedSource{{Application: name, Reason: err.Error()}}}, nil
	}
	checkout := checkoutRepo{url: opts.RepoURL}
	if checkout.url == "" {
		url, err := app.CheckoutRepoURL(slices.Collect(maps.Keys(opts.RefRepos)))
		checkout = checkoutRepo{url: url, ambiguous: errors.Is(err, application.ErrAmbiguousCheckout)}
	}
	var manifests []Manifest
	var skipped []SkippedSource
	for _, source := range app.Sources() {
		stream, reason, err := renderSource(source, app, refs, checkout, opts)
		if err != nil {
			if !opts.SkipUnrenderable || !errors.Is(err, errUnrenderable) {
				return Rendered{}, err
			}
			reason = err.Error()
		}
		if reason != "" {
			skipped = append(skipped, SkippedSource{Application: name, Source: source.String(), Reason: reason})
		}
		parsed, err := parseManifests(stream, opts.RedactionKey)
		if err != nil {
			return Rendered{}, err
		}
		manifests = append(manifests, parsed...)
	}
	manifests, repeated := placeManifests(name, manifests)
	return Rendered{Manifests: manifests, Skipped: skipped, Repeated: repeated}, nil
}

// renderSource renders one source of app. It returns an empty stream for a
// ref-only source. For a source that it skips, in whole or in part, it
// returns the reason together with whatever it did render. That is nothing
// for a source from another repository or a plugin source, and the other
// files for a directory with Jsonnet files. An error that wraps
// errUnrenderable means that ArgoCD would reject the source as it is
// defined, that its $<ref>/ value files cannot be resolved, or that it is
// unknown whether its path is in the checkout. Any other error is a
// failure to render.
func renderSource(source *application.Source, app application.Application, refs map[string]*application.Source, checkout checkoutRepo, opts Options) (stream, skipped string, err error) {
	name := app.Metadata.Name
	if err := source.Validate(); err != nil {
		return "", "", fmt.Errorf("source %s path %q %w: %w", source.RepoURL, source.Path, errUnrenderable, err)
	}
	if source.IsRefOnly() {
		return "", "", nil
	}
	if !source.IsChart() {
		switch {
		case checkout.ambiguous:
			return "", "", fmt.Errorf("source %s path %q %w: %w; pass --repo-url", source.RepoURL, source.Path, errUnrenderable, application.ErrAmbiguousCheckout)
		case checkout.url != "" && !application.SameRepoURL(source.RepoURL, checkout.url):
			return "", "its repository is not the checkout's, " + checkout.url, nil
		}
	}
	if !source.IsChart() {
		if source, err = withOverrides(source, name, opts.Root); err != nil {
			return "", "", err
		}
	}
	switch kind := sourceKind(source, opts.Root); kind {
	case KindHelm:
		stream, err = renderChart(source, refs, checkout, source.ReleaseName(name), app.Namespace(), opts)
		return stream, "", err
	case KindDirectory:
		return renderDirectory(source, opts)
	case KindKustomize:
		build := opts.Kustomize
		if build.KubeVersion == "" {
			build.KubeVersion = opts.KubeVersion
		}
		if len(build.APIVersions) == 0 {
			build.APIVersions = opts.APIVersions
		}
		stream, err = kustomize.Render(filepath.Join(opts.Root, source.Path), source.Kustomize, build)
		if errors.Is(err, kustomize.ErrConflict) {
			return "", "", fmt.Errorf("source %s path %q %w: %w", source.RepoURL, source.Path, errUnrenderable, err)
		}
		return stream, "", err
	default:
		return "", kind.String() + " sources are not rendered", nil
	}
}

// withOverrides returns source with the overrides from its directory in the
// repository checked out at root. As in ArgoCD, .argocd-source.yaml applies
// to all Applications that use the directory. After it,
// .argocd-source-<application>.yaml is merged, which applies to a single
// Application.
func withOverrides(source *application.Source, name, root string) (*application.Source, error) {
	checkout, err := os.OpenRoot(filepath.Clean(root))
	if err != nil {
		return nil, err
	}
	defer func() { _ = checkout.Close() }()
	for _, file := range []string{".argocd-source.yaml", ".argocd-source-" + name + ".yaml"} {
		path := filepath.Join(source.Path, file)
		override, err := checkout.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		slog.Info("merging source overrides", "application", name, "file", path)
		merged, err := source.Merge(override)
		if err != nil {
			return nil, fmt.Errorf("source %s path %q %w: merge %s: %w", source.RepoURL, source.Path, errUnrenderable, path, err)
		}
		source = merged
	}
	if err := source.Validate(); err != nil {
		return nil, fmt.Errorf("source %s path %q %w: %w", source.RepoURL, source.Path, errUnrenderable, err)
	}
	return source, nil
}

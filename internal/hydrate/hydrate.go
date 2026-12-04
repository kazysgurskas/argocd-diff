// Package hydrate renders ArgoCD Applications into the Kubernetes manifests
// they would deploy. Helm charts are pulled from their repository, or read
// from the checkout, and templated. Directories of manifests are read as
// they are. Kustomizations are built. Plugin sources are skipped with a
// warning. Secret values are redacted.
package hydrate

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/kazysgurskas/argocd-diff/internal/application"
	"github.com/kazysgurskas/argocd-diff/internal/helm"
	"github.com/kazysgurskas/argocd-diff/internal/kustomize"
)

// Options tune a render.
type Options struct {
	// Root is the checkout of the GitOps repository. Source paths are
	// relative to it, and so are value files, except the $<ref>/ ones read
	// from RefRepos. Empty means the working directory.
	Root string
	// RepoURL is the repository the checkout is of. It tells which $<ref>/
	// value files and which paths are in the checkout, and which belong to
	// another repository. Empty means the repository named by the
	// Application's ref sources that are not from RefRepos.
	RepoURL string
	// RefRepos maps the URL of another repository to a directory holding a
	// checkout of it. The $<ref>/ value files that a ref source from that
	// repository lends are read from the directory. RepoURL must not be
	// among the keys, and no two keys may name the same repository, as
	// application.SameRepoURL compares them.
	RefRepos map[string]string
	// Charts pulls the charts that sources name from Helm repositories.
	// Renders that share it share its pulls.
	Charts *helm.Charts
	// KubeVersion is the Kubernetes version charts are rendered for, as
	// ArgoCD renders for the destination cluster's, unless a source sets
	// its own.
	KubeVersion string
	// APIVersions are the API versions charts see beyond Kubernetes' own,
	// as ArgoCD passes those the destination cluster serves, unless a
	// source sets its own.
	APIVersions []string
	// RedactionKey keys the HMAC that stands in for each Secret value, so
	// that a value changed between two renders made with one key shows as
	// changed. Empty replaces every value with ***REDACTED***.
	RedactionKey []byte
	// Kustomize carries the `kustomize build` flags for Kustomize sources.
	Kustomize kustomize.BuildOptions
	// SkipUnrenderable logs and skips a source instead of failing the render
	// when ArgoCD would refuse the source, when its $<ref>/ value files
	// cannot be placed, or when nothing says whether its path is in the
	// checkout. A failure to render a source still fails.
	SkipUnrenderable bool
}

// errUnrenderable marks an error in how a source is defined, as opposed to
// a failure to render it. Options.SkipUnrenderable skips the former.
var errUnrenderable = errors.New("cannot be rendered")

// checkoutRepo is what is known about the repository the checkout at
// Options.Root is of.
type checkoutRepo struct {
	// url is the repository, or empty when nothing says which it is: the
	// Application has no ref source outside Options.RefRepos. Every path
	// source is then read from the checkout.
	url string
	// ambiguous means the Application's ref sources outside
	// Options.RefRepos name different repositories and none of them is
	// values, so the checkout could be any of them. Options.RepoURL settles
	// it.
	ambiguous bool
}

// SkippedSource is a source that Render left out, in whole or in part, so
// not everything it would render shows up.
type SkippedSource struct {
	// Application is the name of the Application the source belongs to.
	Application string
	// Source names the source, as application.Source.String does. It is
	// empty when the whole Application was left out.
	Source string
	// Reason says why the source was left out.
	Reason string
}

// RepeatedResource is an object that an Application renders more than
// once. Render keeps the last copy, as ArgoCD does.
type RepeatedResource struct {
	// Application is the name of the Application that renders the object.
	Application string
	// Path is where the copy kept is written below the Application's
	// directory, with forward slashes.
	Path string
	// Count is how many times the Application renders the object.
	Count int
}

// Rendered is what Render makes of an Application.
type Rendered struct {
	// Manifests are the objects the Application renders, in source order,
	// each with a path of its own.
	Manifests []Manifest
	// Skipped are the sources Render left out.
	Skipped []SkippedSource
	// Repeated are the objects rendered more than once.
	Repeated []RepeatedResource
}

// Render renders every source of app into the manifests it would deploy,
// and says which sources it left out and which objects it found more than
// once.
//
// A source that only lends its files under a ref renders nothing. A chart
// named by chart is pulled from its Helm repository. Every other source is
// a path in the checkout at opts.Root. The checkout belongs to one
// repository: opts.RepoURL when set, otherwise the repository the
// Application's ref sources name. A ref source from a repository in
// opts.RefRepos is not counted there, since that repository is not the
// checkout's. A path in another repository is not in the checkout, so that
// source is left out. When the counted ref sources name different
// repositories and none of them is values, nothing says which one the
// checkout is, so a path source cannot be rendered until opts.RepoURL says.
//
// The kind of a path source follows ArgoCD. A helm block or a Chart.yaml
// makes it a Helm chart. A kustomize block or a kustomization file makes it
// a kustomization. A directory block, or nothing special, makes it a
// directory of manifests. A plugin block makes it a plugin source, which
// nothing renders here, so it is left out.
//
// A source ArgoCD would refuse, or whose $<ref>/ value files cannot be
// placed, fails the render. With opts.SkipUnrenderable it is left out
// instead, and so is an Application whose sources share a ref. A failure
// to render a source always fails.
//
// An object rendered more than once, by one source or by several, is kept
// once, its last copy, as ArgoCD does. Different objects that would be
// written to one path get paths of their own, as Manifest.Path describes.
func Render(app application.Application, opts Options) (Rendered, error) {
	name := app.Metadata.Name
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
// ref-only source. For a source it leaves out, in whole or in part, it
// returns the reason, with whatever it did render: nothing for a source
// from another repository or a plugin source, and the other files of a
// directory with Jsonnet files. An error that
// wraps errUnrenderable means ArgoCD would refuse the source as it is
// defined, that its $<ref>/ value files cannot be placed, or that nothing
// says whether its path is in the checkout. Any other error is a failure
// to render.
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

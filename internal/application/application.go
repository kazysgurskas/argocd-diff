// Package application reads ArgoCD Application resources and exposes the
// parts of them that hydration needs.
package application

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	jsonpatch "github.com/evanphx/json-patch/v5"
	"gopkg.in/yaml.v3"
	k8syaml "sigs.k8s.io/yaml"
)

// Application is the subset of an ArgoCD Application that hydration reads.
// It can also be an ApplicationSet, as reported by IsSet.
type Application struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Metadata   struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		Project     string `yaml:"project"`
		Destination struct {
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"destination"`
		Source         *Source         `yaml:"source,omitempty"`
		Sources        []*Source       `yaml:"sources,omitempty"`
		SourceHydrator *SourceHydrator `yaml:"sourceHydrator,omitempty"`
	} `yaml:"spec"`
}

// SourceHydrator holds the settings of ArgoCD's source hydrator. The
// hydrator renders the dry source and commits the result to another branch.
type SourceHydrator struct {
	DrySource *Source `yaml:"drySource"`
}

// Source is one source of an Application. It is a Helm chart set by chart or
// found at path, a directory of manifests, a kustomization, a plugin source,
// or a repository that provides its files to other sources through ref.
type Source struct {
	RepoURL        string           `yaml:"repoURL"`
	Chart          string           `yaml:"chart,omitempty"`
	TargetRevision string           `yaml:"targetRevision"`
	Path           string           `yaml:"path,omitempty"`
	Ref            string           `yaml:"ref,omitempty"`
	Helm           *HelmSource      `yaml:"helm,omitempty"`
	Directory      *DirectorySource `yaml:"directory,omitempty"`
	Kustomize      *KustomizeSource `yaml:"kustomize,omitempty"`
	Plugin         *PluginSource    `yaml:"plugin,omitempty"`
}

// HelmSource holds the Helm settings of a source.
type HelmSource struct {
	ReleaseName             string              `yaml:"releaseName,omitempty"`
	Namespace               string              `yaml:"namespace,omitempty"`
	ValueFiles              []string            `yaml:"valueFiles,omitempty"`
	IgnoreMissingValueFiles bool                `yaml:"ignoreMissingValueFiles,omitempty"`
	Values                  string              `yaml:"values,omitempty"`
	ValuesObject            map[string]any      `yaml:"valuesObject,omitempty"`
	Parameters              []HelmParameter     `yaml:"parameters,omitempty"`
	FileParameters          []HelmFileParameter `yaml:"fileParameters,omitempty"`
	SkipCRDs                bool                `yaml:"skipCrds,omitempty"`
	SkipTests               bool                `yaml:"skipTests,omitempty"`
	SkipSchemaValidation    bool                `yaml:"skipSchemaValidation,omitempty"`
	KubeVersion             string              `yaml:"kubeVersion,omitempty"`
	APIVersions             []string            `yaml:"apiVersions,omitempty"`
}

// HelmParameter sets one Helm value, as `helm template --set` does, or as
// --set-string does when ForceString is set.
type HelmParameter struct {
	Name        string `yaml:"name"`
	Value       string `yaml:"value"`
	ForceString bool   `yaml:"forceString,omitempty"`
}

// HelmFileParameter sets one Helm value to the content of the file at Path,
// as `helm template --set-file` does. Path is resolved like a value file.
type HelmFileParameter struct {
	Name string `yaml:"name"`
	Path string `yaml:"path"`
}

// ValuesYAML is the YAML that ArgoCD merges over the value files: the
// valuesObject when it is set, otherwise values. It is empty when neither
// is set.
func (h *HelmSource) ValuesYAML() (string, error) {
	if h.ValuesObject == nil {
		return h.Values, nil
	}
	out, err := yaml.Marshal(h.ValuesObject)
	if err != nil {
		return "", fmt.Errorf("marshal valuesObject: %w", err)
	}
	return string(out), nil
}

// DirectorySource holds the directory settings of a source.
type DirectorySource struct {
	Recurse                bool   `yaml:"recurse,omitempty"`
	Include                string `yaml:"include,omitempty"`
	Exclude                string `yaml:"exclude,omitempty"`
	DisableExtensionFilter bool   `yaml:"disableExtensionFilter,omitempty"`
}

// KustomizeSource holds the Kustomize settings of a source, which are
// applied to its kustomization before the build, as ArgoCD applies them.
type KustomizeSource struct {
	NamePrefix                string             `yaml:"namePrefix,omitempty"`
	NameSuffix                string             `yaml:"nameSuffix,omitempty"`
	Namespace                 string             `yaml:"namespace,omitempty"`
	Images                    []string           `yaml:"images,omitempty"`
	CommonLabels              map[string]string  `yaml:"commonLabels,omitempty"`
	ForceCommonLabels         bool               `yaml:"forceCommonLabels,omitempty"`
	LabelWithoutSelector      bool               `yaml:"labelWithoutSelector,omitempty"`
	LabelIncludeTemplates     bool               `yaml:"labelIncludeTemplates,omitempty"`
	CommonAnnotations         map[string]string  `yaml:"commonAnnotations,omitempty"`
	ForceCommonAnnotations    bool               `yaml:"forceCommonAnnotations,omitempty"`
	CommonAnnotationsEnvsubst bool               `yaml:"commonAnnotationsEnvsubst,omitempty"`
	Replicas                  []KustomizeReplica `yaml:"replicas,omitempty"`
	Patches                   []KustomizePatch   `yaml:"patches,omitempty"`
	Components                []string           `yaml:"components,omitempty"`
	IgnoreMissingComponents   bool               `yaml:"ignoreMissingComponents,omitempty"`
	Version                   string             `yaml:"version,omitempty"`
	KubeVersion               string             `yaml:"kubeVersion,omitempty"`
	APIVersions               []string           `yaml:"apiVersions,omitempty"`
}

// KustomizeReplica sets the replica count of the workload with the given
// name.
type KustomizeReplica struct {
	Name  string `yaml:"name"`
	Count int64  `yaml:"count"`
}

// KustomizePatch is a patch applied to the resources its target picks. The
// patch is inline or in a file at path, relative to the source.
type KustomizePatch struct {
	Path    string             `yaml:"path,omitempty"`
	Patch   string             `yaml:"patch,omitempty"`
	Target  *KustomizeSelector `yaml:"target,omitempty"`
	Options map[string]bool    `yaml:"options,omitempty"`
}

// KustomizeSelector picks the resources a patch applies to.
type KustomizeSelector struct {
	Group              string `yaml:"group,omitempty"`
	Version            string `yaml:"version,omitempty"`
	Kind               string `yaml:"kind,omitempty"`
	Name               string `yaml:"name,omitempty"`
	Namespace          string `yaml:"namespace,omitempty"`
	LabelSelector      string `yaml:"labelSelector,omitempty"`
	AnnotationSelector string `yaml:"annotationSelector,omitempty"`
}

// PluginSource marks a source as rendered by a config management plugin;
// its settings are not read.
type PluginSource struct{}

// Load reads every ArgoCD Application and ApplicationSet from the YAML
// stream at path. It includes the ones in a list, such as the output of
// `kubectl get applications -o yaml`. Other documents in the stream are
// ignored.
func Load(path string) ([]Application, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var applications []Application
	decoder := yaml.NewDecoder(f)
	for {
		var doc yaml.Node
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return applications, nil
		}
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		found, err := applicationsIn(&doc)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		applications = append(applications, found...)
	}
}

// applicationsIn returns the Application or ApplicationSet that object is,
// or the ones that are items of object when it is a list. Any other object
// is not decoded further, because its spec can have fields with the same
// names as an Application's but different types.
func applicationsIn(object *yaml.Node) ([]Application, error) {
	var header struct {
		APIVersion string    `yaml:"apiVersion"`
		Kind       string    `yaml:"kind"`
		Items      yaml.Node `yaml:"items"`
	}
	if err := object.Decode(&header); err != nil {
		return nil, err
	}
	switch {
	case header.Items.Kind == yaml.SequenceNode:
		var applications []Application
		for _, item := range header.Items.Content {
			found, err := applicationsIn(item)
			if err != nil {
				return nil, err
			}
			applications = append(applications, found...)
		}
		return applications, nil
	case strings.HasPrefix(header.APIVersion, "argoproj.io/") && (header.Kind == "Application" || header.Kind == applicationSetKind):
		var app Application
		if err := object.Decode(&app); err != nil {
			return nil, err
		}
		return []Application{app}, nil
	}
	return nil, nil
}

// applicationSetKind is the kind of an ApplicationSet.
const applicationSetKind = "ApplicationSet"

// IsSet reports whether app is an ApplicationSet. An ApplicationSet has no
// sources of its own. It only has a template that ArgoCD uses to generate
// Applications.
func (app *Application) IsSet() bool {
	return app.Kind == applicationSetKind
}

// Validate rejects an Application whose name cannot be the name of a
// directory. The rendered manifests are written to a directory with that
// name, so a name such as ../web would put them outside the rendered tree.
// Kubernetes also rejects these names.
func (app *Application) Validate() error {
	name := app.Metadata.Name
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("application name %q is not a valid Kubernetes name", name)
	}
	return nil
}

// Namespace is the destination namespace, which defaults to the
// namespace default when the Application sets none, as in `helm template`.
func (app *Application) Namespace() string {
	if app.Spec.Destination.Namespace != "" {
		return app.Spec.Destination.Namespace
	}
	return "default"
}

// Sources returns the application's sources. If more than one field sets
// them, the dry source of sourceHydrator takes precedence over sources, and
// sources take precedence over source, as in ArgoCD.
func (app *Application) Sources() []*Source {
	switch {
	case app.Spec.SourceHydrator != nil && app.Spec.SourceHydrator.DrySource != nil:
		return []*Source{app.Spec.SourceHydrator.DrySource}
	case len(app.Spec.Sources) > 0:
		return app.Spec.Sources
	case app.Spec.Source != nil:
		return []*Source{app.Spec.Source}
	}
	return nil
}

// RefSources maps $<ref> to the source that has that ref, which is how
// ArgoCD keys them for valueFiles. Two sources with the same ref are an
// error, as in ArgoCD.
func (app *Application) RefSources() (map[string]*Source, error) {
	refs := map[string]*Source{}
	for _, source := range app.Sources() {
		if source.Ref == "" {
			continue
		}
		key := "$" + source.Ref
		if _, taken := refs[key]; taken {
			return nil, fmt.Errorf("multiple sources have ref %q", source.Ref)
		}
		refs[key] = source
	}
	return refs, nil
}

// ErrAmbiguousCheckout means that the Application's ref sources use
// different repositories and none of them has the ref values, so the
// checkout's repository can't be determined.
var ErrAmbiguousCheckout = errors.New("the ref sources name different repositories and none of them is values, so which one the checkout is cannot be told")

// CheckoutRepoURL is the repository the Application is rendered from,
// according to its ref sources. A ref source from a repository in
// refRepoURLs is not counted, because that repository is checked out
// somewhere else. The result is the repository that all counted ref sources
// use. When they use different repositories, it is the repository of the
// source with the ref values, because that is the convention for the GitOps
// repository itself. It is empty when no ref source is counted, because
// then the repository is unknown. When the ref sources use different
// repositories and none has the ref values, the error is
// ErrAmbiguousCheckout.
func (app *Application) CheckoutRepoURL(refRepoURLs []string) (string, error) {
	url, values, conflict := "", "", false
	for _, source := range app.Sources() {
		if source.Ref == "" {
			continue
		}
		isRefRepo := func(refRepoURL string) bool { return SameRepoURL(refRepoURL, source.RepoURL) }
		if slices.ContainsFunc(refRepoURLs, isRefRepo) {
			continue
		}
		if source.Ref == "values" {
			values = source.RepoURL
		}
		switch {
		case url == "":
			url = source.RepoURL
		case !SameRepoURL(url, source.RepoURL):
			conflict = true
		}
	}
	switch {
	case !conflict:
		return url, nil
	case values != "":
		return values, nil
	}
	return "", ErrAmbiguousCheckout
}

// SameRepoURL reports whether two URLs refer to the same repository. It
// compares host and path only, so the HTTPS, ssh:// and git@host:path
// forms of one repository match. Case, surrounding space, the user, the
// port, a trailing slash and a .git suffix are ignored.
func SameRepoURL(a, b string) bool {
	return repoURLKey(a) == repoURLKey(b)
}

// repoURLKey reduces a repository URL to host/path. A string that is
// neither a URL nor in the git@host:path form, such as a local path, is
// kept as it is.
func repoURLKey(raw string) string {
	key := strings.ToLower(strings.TrimSpace(raw))
	if strings.Contains(key, "://") {
		if u, err := url.Parse(key); err == nil && u.Host != "" {
			key = u.Hostname() + "/" + strings.TrimPrefix(u.Path, "/")
		}
	} else if host, path, ok := strings.Cut(key, ":"); ok && !strings.Contains(host, "/") {
		// The scp-like form git accepts: [user@]host:path, with no slash
		// before the colon.
		if at := strings.LastIndex(host, "@"); at >= 0 {
			host = host[at+1:]
		}
		key = host + "/" + strings.TrimPrefix(path, "/")
	}
	key = strings.TrimSuffix(key, "/")
	return strings.TrimSuffix(key, ".git")
}

// refName matches the ref names ArgoCD accepts.
var refName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// Validate rejects a source that ArgoCD rejects. That is a source that sets
// more than one of helm, kustomize, directory and plugin, that sets chart
// on a source of another kind, that sets both chart and ref, that sets a
// ref ArgoCD would not accept, that sets a path outside the repository, or
// that sets none of path, chart and ref.
func (s *Source) Validate() error {
	var kinds []string
	if s.Helm != nil {
		kinds = append(kinds, "Helm")
	}
	if s.Kustomize != nil {
		kinds = append(kinds, "Kustomize")
	}
	if s.Directory != nil {
		kinds = append(kinds, "Directory")
	}
	if s.Plugin != nil {
		kinds = append(kinds, "Plugin")
	}
	switch {
	case len(kinds) > 1:
		return fmt.Errorf("multiple source types set: %s", strings.Join(kinds, ", "))
	case s.Chart != "" && len(kinds) == 1 && kinds[0] != "Helm":
		return fmt.Errorf("chart is set on a %s source", kinds[0])
	case s.Chart != "" && s.Ref != "":
		return errors.New("a chart cannot be lent under ref")
	case s.Ref != "" && !refName.MatchString(s.Ref):
		return fmt.Errorf("ref %q may only contain letters, digits, _ and -", s.Ref)
	case s.Path != "" && !filepath.IsLocal(s.Path):
		return errors.New("path must be relative to the repository and stay inside it")
	case s.Path == "" && s.Chart == "" && s.Ref == "":
		return errors.New("none of path, chart and ref is set")
	}
	return nil
}

// Merge returns a copy of the source with the YAML document override merged
// into it as a JSON merge patch. This is how ArgoCD applies the
// .argocd-source.yaml files of a repository. An override changes how the
// source is rendered, but not which files it is rendered from. So repoURL,
// chart, path and targetRevision are kept.
func (s *Source) Merge(override []byte) (*Source, error) {
	original, err := yaml.Marshal(s)
	if err != nil {
		return nil, err
	}
	var merged, exact Source
	if err := yaml.Unmarshal(original, &merged); err != nil {
		return nil, err
	}
	if original, err = k8syaml.YAMLToJSON(original); err != nil {
		return nil, err
	}
	patch, err := k8syaml.YAMLToJSON(override)
	if err != nil {
		return nil, err
	}
	patched, err := jsonpatch.MergePatch(original, patch)
	if err != nil {
		return nil, err
	}
	// Like ArgoCD, this decodes JSON into a copy of the source. The JSON
	// field names are matched in any case, because Argo CD Image Updater
	// writes forcestring. A null in the override changes nothing.
	if err := json.Unmarshal(patched, &merged); err != nil {
		return nil, err
	}
	// JSON decodes the numbers in valuesObject as floats, which means that a
	// large integer is passed to Helm as 1e+06. YAML keeps integers.
	if err := yaml.Unmarshal(patched, &exact); err != nil {
		return nil, err
	}
	if exact.Helm != nil && exact.Helm.ValuesObject != nil {
		merged.Helm.ValuesObject = exact.Helm.ValuesObject
	}
	merged.RepoURL, merged.Chart, merged.Path, merged.TargetRevision = s.RepoURL, s.Chart, s.Path, s.TargetRevision
	return &merged, nil
}

// IsRef reports whether the source provides its files to other sources,
// which refer to them as $<ref>/<file> in valueFiles.
func (s *Source) IsRef() bool {
	return s.Ref != ""
}

// IsRefOnly reports whether the source only provides its files and renders
// nothing itself, because it has neither path nor chart.
func (s *Source) IsRefOnly() bool {
	return s.Ref != "" && s.Path == "" && s.Chart == ""
}

// IsChart reports whether the source refers to a chart in a Helm
// repository. A chart at a path in the Git repository is distinguished from
// a directory by its Chart.yaml. Seeing that file needs the checkout, so
// such a chart is not reported here.
func (s *Source) IsChart() bool {
	return s.Chart != ""
}

// IsDirectory reports whether the source sets directory.
func (s *Source) IsDirectory() bool {
	return s.Directory != nil
}

// IsHelm reports whether the source sets helm, which makes it a Helm chart
// whatever its path holds, as in ArgoCD.
func (s *Source) IsHelm() bool {
	return s.Helm != nil
}

// ValueFiles is the source's Helm value files, in order. There are none
// when the source does not set helm.
func (s *Source) ValueFiles() []string {
	if s.Helm == nil {
		return nil
	}
	return s.Helm.ValueFiles
}

// ReleaseName is the Helm release name, which defaults to fallback when the
// source sets none.
func (s *Source) ReleaseName(fallback string) string {
	if s.Helm != nil && s.Helm.ReleaseName != "" {
		return s.Helm.ReleaseName
	}
	return fallback
}

// String identifies the source by its repository and its chart and version,
// its path, or else its ref.
func (s *Source) String() string {
	switch {
	case s.Chart != "":
		return strings.TrimSpace(s.RepoURL + " chart " + s.Chart + " " + s.TargetRevision)
	case s.Path != "":
		return s.RepoURL + " path " + s.Path
	case s.Ref != "":
		return s.RepoURL + " ref " + s.Ref
	}
	return s.RepoURL
}

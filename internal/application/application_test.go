package application

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const stream = `# Rendered by the root chart.
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: not-an-application
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: web
spec:
  destination:
    namespace: shop
  source:
    repoURL: https://charts.example.com
    chart: web
    targetRevision: 1.2.3
    helm:
      releaseName: storefront
      valueFiles:
        - $values/apps/web/values.yaml
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: docs
  annotations:
    note: "dashes --- inside a string are not a document separator"
spec:
  sources:
    - repoURL: https://github.com/example/gitops
      path: apps/docs
      directory:
        recurse: true
    - repoURL: https://github.com/example/gitops
      ref: values
    - repoURL: https://github.com/example/gitops
      path: apps/docs-kustomize
      kustomize:
        namePrefix: docs-
`

// TestHelmSourceValuesYAML checks ArgoCD's choice between the two inline
// forms: valuesObject wins over values, and integers keep their form.
func TestHelmSourceValuesYAML(t *testing.T) {
	tests := []struct {
		name   string
		source HelmSource
		want   string
	}{
		{name: "neither", want: ""},
		{name: "values", source: HelmSource{Values: "replicas: 2\n"}, want: "replicas: 2\n"},
		{
			name:   "valuesObject wins",
			source: HelmSource{Values: "replicas: 2\n", ValuesObject: map[string]any{"replicas": 3000000000}},
			want:   "replicas: 3000000000\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.source.ValuesYAML()
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("ValuesYAML() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLoadKeepsOnlyArgoApplications(t *testing.T) {
	path := filepath.Join(t.TempDir(), "applications.yaml")
	if err := os.WriteFile(path, []byte(stream), 0o644); err != nil {
		t.Fatal(err)
	}
	apps, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 2 {
		t.Fatalf("loaded %d applications, want 2", len(apps))
	}
	if apps[0].Metadata.Name != "web" || apps[1].Metadata.Name != "docs" {
		t.Errorf("names = %s, %s", apps[0].Metadata.Name, apps[1].Metadata.Name)
	}
	if apps[0].Spec.Source == nil || !apps[0].Spec.Source.IsChart() {
		t.Error("web should have a single chart source")
	}
	if !apps[0].Spec.Source.IsHelm() || apps[0].Spec.Source.Helm.ReleaseName != "storefront" {
		t.Errorf("web's helm block = %+v, want releaseName storefront", apps[0].Spec.Source.Helm)
	}
	if len(apps[1].Spec.Sources) != 3 {
		t.Fatalf("docs has %d sources, want 3", len(apps[1].Spec.Sources))
	}
	if k := apps[1].Spec.Sources[2].Kustomize; k == nil || k.NamePrefix != "docs-" {
		t.Errorf("kustomize block = %+v, want namePrefix docs-", k)
	}
}

// TestLoadReadsHelmSettings checks that the inline values, parameters, file
// parameters and Kubernetes and API versions of a Helm source are read.
func TestLoadReadsHelmSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "applications.yaml")
	content := `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: web
spec:
  source:
    repoURL: https://charts.example.com
    chart: web
    helm:
      values: |
        replicas: 2
      valuesObject:
        image:
          tag: "1.2"
      parameters:
        - name: replicas
          value: "3"
        - name: version
          value: "1.10"
          forceString: true
      fileParameters:
        - name: config
          path: $values/web/config.json
      kubeVersion: 1.30.0
      apiVersions:
        - monitoring.coreos.com/v1
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	apps, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	settings := apps[0].Spec.Source.Helm
	if settings.Values != "replicas: 2\n" {
		t.Errorf("values = %q", settings.Values)
	}
	if image, ok := settings.ValuesObject["image"].(map[string]any); !ok || image["tag"] != "1.2" {
		t.Errorf("valuesObject = %v", settings.ValuesObject)
	}
	wantParameters := []HelmParameter{{Name: "replicas", Value: "3"}, {Name: "version", Value: "1.10", ForceString: true}}
	if !slices.Equal(settings.Parameters, wantParameters) {
		t.Errorf("parameters = %+v, want %+v", settings.Parameters, wantParameters)
	}
	wantFileParameters := []HelmFileParameter{{Name: "config", Path: "$values/web/config.json"}}
	if !slices.Equal(settings.FileParameters, wantFileParameters) {
		t.Errorf("fileParameters = %+v, want %+v", settings.FileParameters, wantFileParameters)
	}
	if settings.KubeVersion != "1.30.0" || !slices.Equal(settings.APIVersions, []string{"monitoring.coreos.com/v1"}) {
		t.Errorf("kubeVersion = %q, apiVersions = %v", settings.KubeVersion, settings.APIVersions)
	}
}

// TestLoadFindsApplications checks that Load reads the Applications and
// ApplicationSets from a list, and that it does not fail on another object
// with the same field names but different types.
func TestLoadFindsApplications(t *testing.T) {
	const web = "{apiVersion: argoproj.io/v1alpha1, kind: Application, metadata: {name: web}, spec: {source: {path: web}}}"
	tests := []struct {
		name, content string
		want          []string
	}{
		{name: "a List", content: "{apiVersion: v1, kind: List, items: [" + web + ", {apiVersion: v1, kind: Namespace, metadata: {name: web}}]}", want: []string{"Application web"}},
		{name: "an ApplicationList", content: "{apiVersion: argoproj.io/v1alpha1, kind: ApplicationList, items: [" + web + "]}", want: []string{"Application web"}},
		{name: "an empty list", content: "{apiVersion: v1, kind: List, items: []}"},
		{name: "an ApplicationSet", content: "{apiVersion: argoproj.io/v1alpha1, kind: ApplicationSet, metadata: {name: shops}, spec: {generators: []}}", want: []string{"ApplicationSet shops"}},
		{name: "a spec.source of another type", content: "{apiVersion: operators.coreos.com/v1alpha1, kind: Subscription, metadata: {name: op}, spec: {source: catalog}}\n---\n" + web, want: []string{"Application web"}},
		{name: "empty documents", content: "---\n---\n# nothing\n---\n" + web, want: []string{"Application web"}},
		{name: "items that are not a sequence", content: "{apiVersion: example.com/v1, kind: Menu, items: {soup: 1}}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "applications.yaml")
			if err := os.WriteFile(path, []byte(tt.content), 0o644); err != nil {
				t.Fatal(err)
			}
			apps, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, app := range apps {
				got = append(got, app.Kind+" "+app.Metadata.Name)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Load() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("expected an error for a missing file")
	}
}

func TestNamespaceDefaultsToDefault(t *testing.T) {
	var app Application
	app.Metadata.Name = "web"
	if got := app.Namespace(); got != "default" {
		t.Errorf("Namespace() = %q, want default", got)
	}
	app.Spec.Destination.Namespace = "shop"
	if got := app.Namespace(); got != "shop" {
		t.Errorf("Namespace() = %q, want shop", got)
	}
}

// TestSources checks which field the sources come from when an Application
// sets more than one.
func TestSources(t *testing.T) {
	const (
		source         = "source: {chart: single}"
		sources        = "sources: [{chart: first}, {chart: second}]"
		sourceHydrator = "sourceHydrator: {drySource: {repoURL: https://github.com/example/gitops, path: dry}, syncSource: {targetBranch: rendered, path: wet}}"
	)
	tests := []struct {
		name string
		spec []string
		want []string
	}{
		{name: "source", spec: []string{source}, want: []string{"chart single"}},
		{name: "sources", spec: []string{sources}, want: []string{"chart first", "chart second"}},
		{name: "source and sources", spec: []string{source, sources}, want: []string{"chart first", "chart second"}},
		{name: "source and empty sources", spec: []string{source, "sources: []"}, want: []string{"chart single"}},
		{name: "all three", spec: []string{source, sources, sourceHydrator}, want: []string{"https://github.com/example/gitops path dry"}},
		{name: "none", spec: []string{"project: default"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var app Application
			if err := yaml.Unmarshal([]byte("spec:\n  "+strings.Join(tt.spec, "\n  ")), &app); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, s := range app.Sources() {
				got = append(got, s.String())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Sources() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestRefSources checks that ref sources are keyed by $<ref>, as in ArgoCD,
// and that a ref set twice is rejected.
func TestRefSources(t *testing.T) {
	values := &Source{RepoURL: "https://github.com/example/gitops", Ref: "values"}
	shared := &Source{RepoURL: "https://github.com/example/shared", Ref: "shared", Path: "defaults"}
	var app Application
	app.Spec.Sources = []*Source{{RepoURL: "https://charts.example.com", Chart: "web"}, values, shared}
	refs, err := app.RefSources()
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || refs["$values"] != values || refs["$shared"] != shared {
		t.Errorf("RefSources() = %v", refs)
	}

	app.Spec.Sources = append(app.Spec.Sources, &Source{RepoURL: "https://github.com/example/other", Ref: "values"})
	if _, err := app.RefSources(); err == nil || !strings.Contains(err.Error(), `ref "values"`) {
		t.Errorf("want a duplicate ref error, got %v", err)
	}
}

func TestCheckoutRepoURL(t *testing.T) {
	gitops := "https://github.com/example/gitops"
	shared := "https://github.com/example/shared"
	other := "https://github.com/example/other"
	tests := []struct {
		name      string
		sources   []*Source
		want      string
		ambiguous bool
	}{
		{"no ref source", []*Source{{RepoURL: "https://charts.example.com", Chart: "web"}}, "", false},
		{"one ref source", []*Source{{RepoURL: gitops, Ref: "values"}}, gitops, false},
		{"ref sources on one repository", []*Source{{RepoURL: gitops, Ref: "values"}, {RepoURL: "https://github.com/Example/gitops.git", Ref: "shared"}}, gitops, false},
		{"ref sources on two repositories, values among them", []*Source{{RepoURL: shared, Ref: "shared"}, {RepoURL: gitops, Ref: "values"}}, gitops, false},
		{"ref sources on two repositories, values last", []*Source{{RepoURL: shared, Ref: "shared"}, {RepoURL: other, Ref: "other"}, {RepoURL: gitops, Ref: "values"}}, gitops, false},
		{"ref sources on two repositories, values first", []*Source{{RepoURL: gitops, Ref: "values"}, {RepoURL: shared, Ref: "shared"}, {RepoURL: other, Ref: "other"}}, gitops, false},
		{"ref sources on two repositories, no values", []*Source{{RepoURL: gitops, Ref: "shared"}, {RepoURL: other, Ref: "other"}}, "", true},
		{"ref sources on two repositories, the first repeated, no values", []*Source{{RepoURL: shared, Ref: "shared"}, {RepoURL: other, Ref: "other"}, {RepoURL: shared, Ref: "again"}}, "", true},
		{"ref sources on one repository, scp-like and HTTPS", []*Source{{RepoURL: "git@github.com:example/gitops.git", Ref: "shared"}, {RepoURL: gitops, Ref: "other"}}, "git@github.com:example/gitops.git", false},
		{"ref sources on one repository, ssh URL and HTTPS", []*Source{{RepoURL: "ssh://git@github.com/example/gitops", Ref: "shared"}, {RepoURL: gitops, Ref: "other"}}, "ssh://git@github.com/example/gitops", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var app Application
			app.Spec.Sources = tt.sources
			got, err := app.CheckoutRepoURL(nil)
			if got != tt.want {
				t.Errorf("CheckoutRepoURL() = %q, want %q", got, tt.want)
			}
			if ambiguous := errors.Is(err, ErrAmbiguousCheckout); ambiguous != tt.ambiguous || (err != nil && !ambiguous) {
				t.Errorf("CheckoutRepoURL() error = %v, want ambiguous %t", err, tt.ambiguous)
			}
		})
	}
}

// TestCheckoutRepoURLDoesNotCountRefRepos checks that a ref source from a
// repository checked out somewhere else is not used to determine the
// checkout's repository, whatever its ref and whichever URL of the
// repository is given.
func TestCheckoutRepoURLDoesNotCountRefRepos(t *testing.T) {
	gitops := "https://github.com/example/gitops"
	releases := "https://github.com/example/releases"
	other := "https://github.com/example/other"
	tests := []struct {
		name        string
		sources     []*Source
		refRepoURLs []string
		want        string
		ambiguous   bool
	}{
		{
			name:        "the only ref source",
			sources:     []*Source{{RepoURL: releases, Ref: "versions"}},
			refRepoURLs: []string{releases},
		},
		{
			name:        "one of two ref sources",
			sources:     []*Source{{RepoURL: gitops, Ref: "apps"}, {RepoURL: releases, Ref: "versions"}},
			refRepoURLs: []string{releases},
			want:        gitops,
		},
		{
			name:        "given by its scp-like url",
			sources:     []*Source{{RepoURL: gitops, Ref: "apps"}, {RepoURL: releases, Ref: "versions"}},
			refRepoURLs: []string{"git@github.com:Example/Releases.git"},
			want:        gitops,
		},
		{
			name:        "the values ref source",
			sources:     []*Source{{RepoURL: gitops, Ref: "apps"}, {RepoURL: releases, Ref: "values"}},
			refRepoURLs: []string{releases},
			want:        gitops,
		},
		{
			name:        "the values ref source, the others disagree",
			sources:     []*Source{{RepoURL: gitops, Ref: "apps"}, {RepoURL: other, Ref: "other"}, {RepoURL: releases, Ref: "values"}},
			refRepoURLs: []string{releases},
			ambiguous:   true,
		},
		{
			name:        "another repository given",
			sources:     []*Source{{RepoURL: gitops, Ref: "apps"}, {RepoURL: releases, Ref: "versions"}},
			refRepoURLs: []string{other},
			ambiguous:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var app Application
			app.Spec.Sources = tt.sources
			got, err := app.CheckoutRepoURL(tt.refRepoURLs)
			if got != tt.want {
				t.Errorf("CheckoutRepoURL() = %q, want %q", got, tt.want)
			}
			if ambiguous := errors.Is(err, ErrAmbiguousCheckout); ambiguous != tt.ambiguous || (err != nil && !ambiguous) {
				t.Errorf("CheckoutRepoURL() error = %v, want ambiguous %t", err, tt.ambiguous)
			}
		})
	}
}

func TestSameRepoURL(t *testing.T) {
	tests := []struct {
		name string
		a, b string
		want bool
	}{
		{"equal", "https://github.com/example/gitops", "https://github.com/example/gitops", true},
		{"case", "https://github.com/Example/GitOps", "https://github.com/example/gitops", true},
		{"git suffix", "https://github.com/example/gitops.git", "https://github.com/example/gitops", true},
		{"trailing slash", "https://github.com/example/gitops/", "https://github.com/example/gitops", true},
		{"space", " https://github.com/example/gitops\n", "https://github.com/example/gitops", true},
		{"other repository", "https://github.com/example/ip-lists", "https://github.com/example/gitops", false},
		{"other host", "https://gitlab.com/example/gitops", "https://github.com/example/gitops", false},
		{"scp-like", "git@github.com:example/gitops.git", "https://github.com/example/gitops", true},
		{"ssh URL", "ssh://git@github.com/example/gitops.git", "https://github.com/example/gitops", true},
		{"ssh URL with port", "ssh://git@github.com:22/example/gitops", "git@github.com:example/gitops", true},
		{"user and token", "https://bot:token@github.com/example/gitops", "https://github.com/example/gitops", true},
		{"http", "http://github.com/example/gitops", "https://github.com/example/gitops", true},
		{"scp-like, other repository", "git@github.com:example/ip-lists.git", "https://github.com/example/gitops", false},
		{"scp-like, other host", "git@gitlab.com:example/gitops.git", "https://github.com/example/gitops", false},
		{"local path", "/srv/git/gitops.git", "/srv/git/gitops/", true},
		{"local path and URL", "/srv/git/gitops", "https://github.com/example/gitops", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SameRepoURL(tt.a, tt.b); got != tt.want {
				t.Errorf("SameRepoURL(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

func TestSourceKinds(t *testing.T) {
	tests := []struct {
		name                                   string
		source                                 Source
		chart, directory, helm, isRef, refOnly bool
	}{
		{"chart", Source{Chart: "web"}, true, false, false, false, false},
		{"chart with values", Source{Chart: "web", Helm: &HelmSource{}}, true, false, true, false, false},
		{"directory", Source{Path: "apps/web", Directory: &DirectorySource{}}, false, true, false, false, false},
		{"helm path", Source{Path: "charts/web", Helm: &HelmSource{}}, false, false, true, false, false},
		{"ref only", Source{Ref: "values"}, false, false, false, true, true},
		{"ref with path", Source{Ref: "values", Path: "apps/web"}, false, false, false, true, false},
		{"bare path", Source{Path: "apps/web"}, false, false, false, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.source.IsChart(); got != tt.chart {
				t.Errorf("IsChart() = %v", got)
			}
			if got := tt.source.IsDirectory(); got != tt.directory {
				t.Errorf("IsDirectory() = %v", got)
			}
			if got := tt.source.IsHelm(); got != tt.helm {
				t.Errorf("IsHelm() = %v", got)
			}
			if got := tt.source.IsRef(); got != tt.isRef {
				t.Errorf("IsRef() = %v", got)
			}
			if got := tt.source.IsRefOnly(); got != tt.refOnly {
				t.Errorf("IsRefOnly() = %v", got)
			}
		})
	}
}

// TestApplicationValidate checks that a name that would put the rendered
// manifests outside a directory of their own is rejected.
func TestApplicationValidate(t *testing.T) {
	for name, valid := range map[string]bool{
		"web": true, "web.stage.cluster-1": true,
		"": false, ".": false, "..": false, "../web": false, "/web": false, `..\web`: false,
	} {
		t.Run(name, func(t *testing.T) {
			var app Application
			app.Metadata.Name = name
			if err := app.Validate(); (err == nil) != valid {
				t.Errorf("Validate() = %v, want valid = %v", err, valid)
			}
		})
	}
}

// TestValidate checks which sources are rejected, with ArgoCD's reasons,
// and that every form of source that ArgoCD accepts passes.
func TestValidate(t *testing.T) {
	valid := map[string]Source{
		"chart":           {Chart: "web"},
		"chart with helm": {Chart: "web", Helm: &HelmSource{}},
		"helm path":       {Path: "charts/web", Helm: &HelmSource{}},
		"directory":       {Path: "apps/web", Directory: &DirectorySource{}},
		"kustomize":       {Path: "apps/web", Kustomize: &KustomizeSource{}},
		"plugin":          {Path: "apps/web", Plugin: &PluginSource{}},
		"bare path":       {Path: "apps/web"},
		"ref only":        {Ref: "values"},
		"ref with path":   {Ref: "shared_values-1", Path: "defaults"},
		"repository root": {Path: "."},
	}
	for name, s := range valid {
		t.Run(name, func(t *testing.T) {
			if err := s.Validate(); err != nil {
				t.Errorf("Validate() = %v, want nil", err)
			}
		})
	}
	invalid := map[string]struct {
		source Source
		want   string
	}{
		"helm and directory":     {Source{Path: "a", Helm: &HelmSource{}, Directory: &DirectorySource{}}, "multiple source types set: Helm, Directory"},
		"kustomize and plugin":   {Source{Path: "a", Kustomize: &KustomizeSource{}, Plugin: &PluginSource{}}, "multiple source types set: Kustomize, Plugin"},
		"chart with directory":   {Source{Chart: "web", Directory: &DirectorySource{}}, "chart is set on a Directory source"},
		"chart under ref":        {Source{Chart: "web", Ref: "values"}, "lent under ref"},
		"ref with a space":       {Source{Ref: "my values"}, "may only contain"},
		"absolute path":          {Source{Path: "/apps/web"}, "path must be relative"},
		"path outside":           {Source{Path: "apps/../../web"}, "stay inside it"},
		"nothing to render":      {Source{RepoURL: "https://github.com/example/gitops"}, "none of path, chart and ref"},
		"helm block and nothing": {Source{Helm: &HelmSource{}}, "none of path, chart and ref"},
	}
	for name, tt := range invalid {
		t.Run(name, func(t *testing.T) {
			err := tt.source.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Validate() = %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

func TestReleaseNameFallsBackToApplication(t *testing.T) {
	s := Source{Chart: "web"}
	if got := s.ReleaseName("app"); got != "app" {
		t.Errorf("ReleaseName() = %q, want app", got)
	}
	s.Helm = &HelmSource{ReleaseName: "storefront"}
	if got := s.ReleaseName("app"); got != "storefront" {
		t.Errorf("ReleaseName() = %q, want storefront", got)
	}
}

func TestSourceString(t *testing.T) {
	tests := []struct {
		name   string
		source Source
		want   string
	}{
		{name: "chart", source: Source{RepoURL: "https://charts.example.com", Chart: "web", TargetRevision: "1.2.3"}, want: "https://charts.example.com chart web 1.2.3"},
		{name: "chart without a version", source: Source{RepoURL: "https://charts.example.com", Chart: "web"}, want: "https://charts.example.com chart web"},
		{name: "path", source: Source{RepoURL: "https://github.com/example/gitops", Path: "apps/web"}, want: "https://github.com/example/gitops path apps/web"},
		{name: "ref", source: Source{RepoURL: "https://github.com/example/gitops", Ref: "values"}, want: "https://github.com/example/gitops ref values"},
		{name: "repository only", source: Source{RepoURL: "https://github.com/example/gitops"}, want: "https://github.com/example/gitops"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.source.String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestSourceMerge checks how an override changes a source. Mappings are
// merged, lists are replaced, and field names match in any case. The fields
// that say where the source is are kept.
func TestSourceMerge(t *testing.T) {
	source := Source{RepoURL: "https://github.com/example/gitops", Path: "charts/web", TargetRevision: "main", Helm: &HelmSource{
		ReleaseName:  "web",
		ValuesObject: map[string]any{"memory": 8388608, "image": map[string]any{"name": "web", "tag": "1.0"}},
		Parameters:   []HelmParameter{{Name: "a", Value: "1"}, {Name: "b", Value: "2"}},
	}}
	tests := []struct {
		name, override string
		want           func(*Source)
	}{
		{name: "an empty override", want: func(*Source) {}},
		{name: "a null", override: "helm: {parameters: null, valuesObject: null}", want: func(*Source) {}},
		{
			name:     "a list",
			override: "helm:\n  parameters:\n  - name: image.tag\n    value: '1.10'\n    forcestring: true\n",
			want: func(s *Source) {
				s.Helm.Parameters = []HelmParameter{{Name: "image.tag", Value: "1.10", ForceString: true}}
			},
		},
		{
			name:     "a nested mapping",
			override: "helm: {valuesObject: {image: {tag: '1.1'}}}",
			want: func(s *Source) {
				s.Helm.ValuesObject = map[string]any{"memory": 8388608, "image": map[string]any{"name": "web", "tag": "1.1"}}
			},
		},
		{
			name:     "another block",
			override: "kustomize: {images: ['web:1.1']}",
			want:     func(s *Source) { s.Kustomize = &KustomizeSource{Images: []string{"web:1.1"}} },
		},
		{
			name:     "where the source is",
			override: "{repoURL: https://example.com/other, chart: other, path: other, targetRevision: other}",
			want:     func(*Source) {},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want, settings := source, *source.Helm
			want.Helm = &settings
			tt.want(&want)
			got, err := source.Merge([]byte(tt.override))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(*got, want) {
				t.Errorf("Merge() = %+v with helm %+v, want %+v with helm %+v", *got, *got.Helm, want, *want.Helm)
			}
		})
	}
	if _, err := source.Merge([]byte("helm: [")); err == nil {
		t.Error("an override that does not parse must be an error")
	}
}

package hydrate

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kazysgurskas/argocd-diff/internal/application"
	"github.com/kazysgurskas/argocd-diff/internal/helm"
)

const (
	gitops   = "https://github.com/example/gitops"
	releases = "https://github.com/example/releases"
)

// webChart is a chart whose ConfigMap prints the greeting and replicas
// values, for tests that check which value files were applied.
var webChart = map[string]string{
	"charts/web/Chart.yaml":  "apiVersion: v2\nname: web\nversion: 0.1.0\n",
	"charts/web/values.yaml": "greeting: hello\nreplicas: 1\n",
	"charts/web/templates/configmap.yaml": `apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}
  namespace: {{ .Release.Namespace }}
data:
  greeting: {{ .Values.greeting }}
  replicas: {{ .Values.replicas | quote }}
`,
}

// TestRenderChartFromPath pins that a path source holding a Chart.yaml is
// templated as a Helm chart, with the release name and namespace from the
// Application, and valueFiles resolved against the chart's path or, under
// $values/, against the checkout.
func TestRenderChartFromPath(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, webChart)
	writeTree(t, root, map[string]string{
		"charts/web/values-stage.yaml": "greeting: hi\n",
		"apps/web/values.yaml":         "replicas: 3\n",
	})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Destination.Namespace = "shop"
	app.Spec.Sources = []*application.Source{
		{RepoURL: gitops, Path: "charts/web", Helm: &application.HelmSource{ValueFiles: []string{"values-stage.yaml", "$values/apps/web/values.yaml"}}},
		{RepoURL: gitops, Ref: "values"},
	}
	rendered, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion})
	manifests := rendered.Manifests
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 {
		t.Fatalf("rendered %d manifests, want 1", len(manifests))
	}
	m := manifests[0]
	if m.Kind != "ConfigMap" || m.Name != "web" || m.Namespace != "shop" {
		t.Errorf("manifest = %s %s/%s, want ConfigMap shop/web", m.Kind, m.Namespace, m.Name)
	}
	for _, want := range []string{"greeting: hi", `replicas: "3"`} {
		if !strings.Contains(m.Content, want) {
			t.Errorf("missing %q in:\n%s", want, m.Content)
		}
	}
}

// TestRenderChartHooksAndSkips pins that a chart's hooks are rendered as
// manifests of their own, and that helm.skipCrds and helm.skipTests leave
// out its CRDs and test hooks, as in ArgoCD.
func TestRenderChartHooksAndSkips(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"charts/hooked/Chart.yaml":               "apiVersion: v2\nname: hooked\nversion: 0.1.0\n",
		"charts/hooked/crds/crd.yaml":            "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\n",
		"charts/hooked/templates/configmap.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\n",
		"charts/hooked/templates/migrate.yaml":   "apiVersion: batch/v1\nkind: Job\nmetadata:\n  name: migrate\n  annotations:\n    helm.sh/hook: post-upgrade\n",
		"charts/hooked/templates/test.yaml":      "apiVersion: v1\nkind: Pod\nmetadata:\n  name: test\n  annotations:\n    helm.sh/hook: test\n",
	})
	tests := []struct {
		name  string
		helm  *application.HelmSource
		kinds []string
	}{
		{name: "by default", kinds: []string{"ConfigMap", "CustomResourceDefinition", "Job", "Pod"}},
		{name: "skipCrds", helm: &application.HelmSource{SkipCRDs: true}, kinds: []string{"ConfigMap", "Job", "Pod"}},
		{name: "skipTests", helm: &application.HelmSource{SkipTests: true}, kinds: []string{"ConfigMap", "CustomResourceDefinition", "Job"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var app application.Application
			app.Metadata.Name = "hooked"
			app.Spec.Source = &application.Source{RepoURL: gitops, Path: "charts/hooked", Helm: tt.helm}
			rendered, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion})
			manifests := rendered.Manifests
			if err != nil {
				t.Fatal(err)
			}
			var kinds []string
			for _, m := range manifests {
				kinds = append(kinds, m.Kind)
			}
			slices.Sort(kinds)
			if !slices.Equal(kinds, tt.kinds) {
				t.Errorf("rendered kinds %v, want %v", kinds, tt.kinds)
			}
		})
	}
}

// TestRenderChartAppliesHelmSettings pins that the inline values, the
// parameters and the file parameters of a source reach the chart over its
// value files, as ArgoCD passes them. A comma in a parameter is part of
// the value, and a file parameter is placed like a value file, here
// through the values ref.
func TestRenderChartAppliesHelmSettings(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"charts/web/Chart.yaml":        "apiVersion: v2\nname: web\nversion: 0.1.0\n",
		"charts/web/values.yaml":       "greeting: hello\nreplicas: 1\nhosts: none\nconfig: none\n",
		"charts/web/values-stage.yaml": "greeting: hi\nreplicas: 2\n",
		"charts/web/templates/configmap.yaml": `apiVersion: v1
kind: ConfigMap
metadata:
  name: web
data:
  greeting: {{ .Values.greeting }}
  replicas: {{ .Values.replicas | quote }}
  hosts: {{ .Values.hosts | quote }}
  config: {{ .Values.config | quote }}
`,
		"apps/web/config.txt": "from-file",
	})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: gitops, Path: "charts/web", Helm: &application.HelmSource{
			ValueFiles:     []string{"values-stage.yaml"},
			Values:         "greeting: inline\n",
			Parameters:     []application.HelmParameter{{Name: "replicas", Value: "3"}, {Name: "hosts", Value: "a.example.com,b.example.com"}},
			FileParameters: []application.HelmFileParameter{{Name: "config", Path: "$values/apps/web/config.txt"}},
		}},
		{RepoURL: gitops, Ref: "values"},
	}
	rendered, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion})
	manifests := rendered.Manifests
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 {
		t.Fatalf("rendered %d manifests, want 1", len(manifests))
	}
	for _, want := range []string{"greeting: inline", `replicas: "3"`, `hosts: "a.example.com,b.example.com"`, `config: "from-file"`} {
		if !strings.Contains(manifests[0].Content, want) {
			t.Errorf("missing %q in:\n%s", want, manifests[0].Content)
		}
	}

	app.Spec.Sources[0].Helm.FileParameters[0].Path = "$missing/config.txt"
	if _, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion}); !errors.Is(err, errUnrenderable) {
		t.Errorf("a file parameter under an unknown ref: want an unrenderable error, got %v", err)
	}
}

// TestRenderChartVersions pins that a chart is rendered for the cluster's
// Kubernetes and API versions from Options, and that a source's
// helm.kubeVersion and helm.apiVersions replace them, as in ArgoCD.
func TestRenderChartVersions(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"charts/web/Chart.yaml": "apiVersion: v2\nname: web\nversion: 0.1.0\n",
		"charts/web/templates/configmap.yaml": `apiVersion: v1
kind: ConfigMap
metadata:
  name: web
data:
  kube: {{ .Capabilities.KubeVersion.Version }}
  monitoring: {{ .Capabilities.APIVersions.Has "monitoring.coreos.com/v1" | quote }}
  example: {{ .Capabilities.APIVersions.Has "example.com/v1" | quote }}
`,
	})
	opts := Options{Root: root, KubeVersion: "1.35.6", APIVersions: []string{"monitoring.coreos.com/v1"}}
	tests := []struct {
		name string
		helm *application.HelmSource
		want []string
	}{
		{
			name: "the cluster's",
			want: []string{"kube: v1.35.6", `monitoring: "true"`, `example: "false"`},
		},
		{
			name: "the source's own",
			helm: &application.HelmSource{KubeVersion: "1.30.0", APIVersions: []string{"example.com/v1"}},
			want: []string{"kube: v1.30.0", `monitoring: "false"`, `example: "true"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var app application.Application
			app.Metadata.Name = "web"
			app.Spec.Source = &application.Source{RepoURL: gitops, Path: "charts/web", Helm: tt.helm}
			rendered, err := Render(app, opts)
			manifests := rendered.Manifests
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.want {
				if !strings.Contains(manifests[0].Content, want) {
					t.Errorf("missing %q in:\n%s", want, manifests[0].Content)
				}
			}
		})
	}
}

// TestRenderResolvesAnyRefName pins that $<ref>/ works for every ref name,
// not only values, and that the path after it is relative to the checkout.
func TestRenderResolvesAnyRefName(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, webChart)
	writeTree(t, root, map[string]string{"defaults/web.yaml": "greeting: shared\n"})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: gitops, Path: "charts/web", Helm: &application.HelmSource{ValueFiles: []string{"$shared/defaults/web.yaml"}}},
		{RepoURL: gitops, Ref: "shared"},
	}
	rendered, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion})
	manifests := rendered.Manifests
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 || !strings.Contains(manifests[0].Content, "greeting: shared") {
		t.Errorf("manifests = %+v, want the shared greeting", manifests)
	}
}

// TestRenderRefusesUnknownRef pins that a valueFiles entry naming a ref no
// source sets fails, naming the refs there are, and is skipped only when
// asked.
func TestRenderRefusesUnknownRef(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, webChart)
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: gitops, Path: "charts/web", Helm: &application.HelmSource{ValueFiles: []string{"$missing/web.yaml"}}},
		{RepoURL: gitops, Ref: "values"},
	}
	_, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion})
	for _, want := range []string{`no source has ref "missing"`, "refs: $values", "valueFiles entry $missing/web.yaml"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v lacks %q", err, want)
		}
	}
	rendered, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion, SkipUnrenderable: true})
	manifests, skipped := rendered.Manifests, rendered.Skipped
	if err != nil || len(manifests) != 0 {
		t.Errorf("with SkipUnrenderable: manifests = %+v, err = %v; want none and nil", manifests, err)
	}
	if len(skipped) != 1 || skipped[0].Source != gitops+" path charts/web" || !strings.Contains(skipped[0].Reason, `no source has ref "missing"`) {
		t.Errorf("skipped = %+v, want the chart source with the reason", skipped)
	}
}

// TestRenderRefusesDuplicateRef pins that two sources with one ref fail
// the application, as in ArgoCD, and that SkipUnrenderable skips the
// application rather than guessing which source $<ref> means.
func TestRenderRefusesDuplicateRef(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"apps/web/a.yaml": "kind: ConfigMap\nmetadata:\n  name: a\n"})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: gitops, Path: "apps/web", Directory: &application.DirectorySource{}},
		{RepoURL: gitops, Ref: "values"},
		{RepoURL: "https://github.com/example/other", Ref: "values"},
	}
	if _, err := Render(app, Options{Root: root}); err == nil || !strings.Contains(err.Error(), "multiple sources have ref") {
		t.Errorf("want a duplicate ref error, got %v", err)
	}
	rendered, err := Render(app, Options{Root: root, SkipUnrenderable: true})
	manifests, skipped := rendered.Manifests, rendered.Skipped
	if err != nil || len(manifests) != 0 {
		t.Errorf("with SkipUnrenderable: manifests = %+v, err = %v; want none and nil", manifests, err)
	}
	if len(skipped) != 1 || skipped[0].Application != "web" || skipped[0].Source != "" || !strings.Contains(skipped[0].Reason, "multiple sources have ref") {
		t.Errorf("skipped = %+v, want the whole application with the reason", skipped)
	}
}

// TestRenderSkipsUnrenderableSourcesWhenAsked pins that with
// SkipUnrenderable a source ArgoCD would refuse is left out, and returned
// with the reason, while the other sources still render, and that without
// it the render fails.
func TestRenderSkipsUnrenderableSourcesWhenAsked(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"apps/web/a.yaml": "kind: ConfigMap\nmetadata:\n  name: a\n"})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: gitops, Path: "apps/bad", Helm: &application.HelmSource{}, Directory: &application.DirectorySource{}},
		{RepoURL: gitops, Path: "apps/web", Directory: &application.DirectorySource{}},
	}
	if _, err := Render(app, Options{Root: root}); err == nil || !strings.Contains(err.Error(), "multiple source types set: Helm, Directory") {
		t.Errorf("want ArgoCD's refusal, got %v", err)
	}
	rendered, err := Render(app, Options{Root: root, SkipUnrenderable: true})
	manifests, skipped := rendered.Manifests, rendered.Skipped
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 || manifests[0].Name != "a" {
		t.Errorf("manifests = %+v, want the one from the valid source", manifests)
	}
	if len(skipped) != 1 || skipped[0].Source != gitops+" path apps/bad" || !strings.Contains(skipped[0].Reason, "multiple source types set") {
		t.Errorf("skipped = %+v, want the refused source with the reason", skipped)
	}
}

// TestRenderMissingValuesFileAlwaysFails pins that a value file that does
// not exist is a failure to render, named after its valueFiles entry, and
// is not skipped by SkipUnrenderable.
func TestRenderMissingValuesFileAlwaysFails(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, webChart)
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: gitops, Path: "charts/web", Helm: &application.HelmSource{ValueFiles: []string{"$values/apps/web/missing.yaml"}}},
		{RepoURL: gitops, Ref: "values"},
	}
	for _, skip := range []bool{false, true} {
		_, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion, SkipUnrenderable: skip})
		if err == nil || !strings.Contains(err.Error(), "valueFiles entry $values/apps/web/missing.yaml") {
			t.Errorf("SkipUnrenderable=%v: want an error naming the entry, got %v", skip, err)
		}
	}
}

// TestRenderChartFromPathBuildsDependencies pins that a chart in the
// checkout gets the dependencies its Chart.yaml declares before it is
// templated, and that the checkout is left as it was.
func TestRenderChartFromPathBuildsDependencies(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"charts/common/Chart.yaml":          "apiVersion: v2\nname: common\nversion: 0.1.0\ntype: library\n",
		"charts/common/templates/_name.tpl": `{{- define "common.name" -}}from-common{{- end -}}`,
		"charts/web/Chart.yaml": "apiVersion: v2\nname: web\nversion: 0.1.0\ndependencies:\n" +
			"  - name: common\n    version: 0.1.0\n    repository: file://../common\n",
		"charts/web/templates/configmap.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ include \"common.name\" . }}\n",
	})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Source = &application.Source{RepoURL: gitops, Path: "charts/web"}
	rendered, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion})
	manifests := rendered.Manifests
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 || manifests[0].Name != "from-common" {
		t.Errorf("manifests = %+v, want one ConfigMap named by the dependency's template", manifests)
	}
	for _, name := range []string{"charts/web/Chart.lock", "charts/web/charts"} {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			t.Errorf("%s was written into the checkout", name)
		}
	}
}

// TestRenderHelmSourceIsAChart pins ArgoCD's precedence the other way: a
// source that sets helm is a Helm chart whatever its path holds, so one
// without a Chart.yaml fails as a chart rather than being read as a
// directory.
func TestRenderHelmSourceIsAChart(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"apps/web/configmap.yaml": "kind: ConfigMap\nmetadata:\n  name: raw\n"})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Source = &application.Source{RepoURL: gitops, Path: "apps/web", Helm: &application.HelmSource{}}
	if _, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion}); err == nil || !strings.Contains(err.Error(), "Chart.yaml") {
		t.Errorf("want a missing Chart.yaml error, got %v", err)
	}
}

// TestRenderRejectsSourceWithoutPath pins that a source with none of path,
// chart and ref is refused rather than read as a chart at the root of the
// checkout.
func TestRenderRejectsSourceWithoutPath(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"Chart.yaml": "apiVersion: v2\nname: root\nversion: 0.1.0\n"})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Source = &application.Source{RepoURL: gitops}
	if _, err := Render(app, Options{Root: root}); err == nil || !strings.Contains(err.Error(), "none of path, chart and ref") {
		t.Errorf("want a refusal, got %v", err)
	}
}

// TestRenderRefusesRefFromAnotherRepository pins the fix for refs that
// name more than one repository: a $<ref>/ file lent by a source whose
// repository is not the checkout's cannot be read from the checkout, so it
// is refused. With the checkout's repository given, the other ref works.
func TestRenderRefusesRefFromAnotherRepository(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, webChart)
	writeTree(t, root, map[string]string{"defaults/web.yaml": "greeting: shared\n"})
	shared := "https://github.com/example/shared"
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: gitops, Path: "charts/web", Helm: &application.HelmSource{ValueFiles: []string{"$shared/defaults/web.yaml"}}},
		{RepoURL: gitops, Ref: "values"},
		{RepoURL: shared, Ref: "shared"},
	}
	_, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion})
	if err == nil || !errors.Is(err, errUnrenderable) || !strings.Contains(err.Error(), "not the checkout") {
		t.Errorf("want a refusal of the foreign ref, got %v", err)
	}

	// Told that the checkout is the shared repository, the shared ref
	// resolves and the chart, now foreign, is skipped.
	rendered, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion, RepoURL: shared})
	manifests := rendered.Manifests
	if err != nil || len(manifests) != 0 {
		t.Errorf("with the shared repository as checkout: manifests = %+v, err = %v; want the chart skipped as foreign", manifests, err)
	}
	app.Spec.Sources[0].RepoURL = shared
	rendered, err = Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion, RepoURL: shared})
	manifests = rendered.Manifests
	if err != nil || len(manifests) != 1 || !strings.Contains(manifests[0].Content, "greeting: shared") {
		t.Errorf("with the chart in the shared repository: manifests = %+v, err = %v; want the shared greeting", manifests, err)
	}
}

// TestRenderReadsRefFromRefRepos pins that a $<ref>/ file lent by a source
// from another repository is read from the checkout of that repository in
// RefRepos, next to the value files of the checkout itself, and that a file
// missing there always fails the render, as one missing from the checkout
// does.
func TestRenderReadsRefFromRefRepos(t *testing.T) {
	root, releasesDir := t.TempDir(), t.TempDir()
	writeTree(t, root, webChart)
	writeTree(t, root, map[string]string{"apps/web/values.yaml": "replicas: 3\n"})
	writeTree(t, releasesDir, map[string]string{"apps/web/version.yaml": "greeting: released\n"})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: gitops, Path: "charts/web", Helm: &application.HelmSource{ValueFiles: []string{"$values/apps/web/values.yaml", "$versions/apps/web/version.yaml"}}},
		{RepoURL: gitops, Ref: "values"},
		{RepoURL: releases, Ref: "versions"},
	}
	opts := Options{Root: root, KubeVersion: helm.DefaultKubeVersion, RefRepos: map[string]string{releases: releasesDir}}
	rendered, err := Render(app, opts)
	manifests := rendered.Manifests
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 {
		t.Fatalf("rendered %d manifests, want 1", len(manifests))
	}
	for _, want := range []string{"greeting: released", `replicas: "3"`} {
		if !strings.Contains(manifests[0].Content, want) {
			t.Errorf("missing %q in:\n%s", want, manifests[0].Content)
		}
	}

	app.Spec.Sources[0].Helm.ValueFiles = []string{"$versions/apps/web/missing.yaml"}
	for _, skip := range []bool{false, true} {
		opts.SkipUnrenderable = skip
		_, err := Render(app, opts)
		if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "valueFiles entry $versions/apps/web/missing.yaml") {
			t.Errorf("SkipUnrenderable=%v: want an error naming the entry, got %v", skip, err)
		}
	}
}

// TestRenderDoesNotTakeRefRepoForCheckout pins that a ref source from a
// repository in RefRepos is not counted when the checkout's repository is
// worked out from the ref sources. So the path source in the GitOps
// repository still renders when that ref source is the only one, when it is
// the values one, and when counting it would make the ref sources disagree.
func TestRenderDoesNotTakeRefRepoForCheckout(t *testing.T) {
	root, releasesDir := t.TempDir(), t.TempDir()
	writeTree(t, root, webChart)
	writeTree(t, releasesDir, map[string]string{"apps/web/version.yaml": "greeting: released\n"})
	tests := []struct {
		name string
		ref  string
		refs []*application.Source
	}{
		{
			name: "the only ref source",
			ref:  "versions",
			refs: []*application.Source{{RepoURL: releases, Ref: "versions"}},
		},
		{
			name: "the values ref source",
			ref:  "values",
			refs: []*application.Source{{RepoURL: gitops, Ref: "apps"}, {RepoURL: releases, Ref: "values"}},
		},
		{
			name: "ref sources that disagree and none is values",
			ref:  "versions",
			refs: []*application.Source{{RepoURL: gitops, Ref: "apps"}, {RepoURL: releases, Ref: "versions"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var app application.Application
			app.Metadata.Name = "web"
			chart := &application.Source{RepoURL: gitops, Path: "charts/web", Helm: &application.HelmSource{ValueFiles: []string{"$" + tt.ref + "/apps/web/version.yaml"}}}
			app.Spec.Sources = append([]*application.Source{chart}, tt.refs...)
			opts := Options{Root: root, KubeVersion: helm.DefaultKubeVersion, RefRepos: map[string]string{releases: releasesDir}}
			rendered, err := Render(app, opts)
			manifests := rendered.Manifests
			if err != nil {
				t.Fatal(err)
			}
			if len(manifests) != 1 || !strings.Contains(manifests[0].Content, "greeting: released") {
				t.Errorf("manifests = %+v, want the chart rendered with the released greeting", manifests)
			}
		})
	}
}

// TestRenderMatchesSSHAndHTTPSForms pins that the SSH and HTTPS URLs of
// one repository name the same checkout: ref sources that mix them agree,
// and an HTTPS --repo-url matches Applications written with SSH.
func TestRenderMatchesSSHAndHTTPSForms(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, webChart)
	writeTree(t, root, map[string]string{"defaults/web.yaml": "greeting: shared\n"})
	ssh := "git@github.com:example/gitops.git"
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: ssh, Path: "charts/web", Helm: &application.HelmSource{ValueFiles: []string{"$shared/defaults/web.yaml"}}},
		{RepoURL: ssh, Ref: "shared"},
		{RepoURL: "ssh://git@github.com/example/gitops", Ref: "other"},
		{RepoURL: gitops, Ref: "third"},
	}
	for name, opts := range map[string]Options{
		"without --repo-url":       {Root: root, KubeVersion: helm.DefaultKubeVersion},
		"with an HTTPS --repo-url": {Root: root, KubeVersion: helm.DefaultKubeVersion, RepoURL: gitops},
	} {
		rendered, err := Render(app, opts)
		manifests := rendered.Manifests
		if err != nil || len(manifests) != 1 || !strings.Contains(manifests[0].Content, "greeting: shared") {
			t.Errorf("%s: manifests = %+v, err = %v; want the shared greeting", name, manifests, err)
		}
	}
}

// TestRenderNeedsRepoURLWhenRefsDisagree pins that with ref sources on
// different repositories and none named values, a $<ref>/ file is refused
// with a pointer to --repo-url rather than guessed.
func TestRenderNeedsRepoURLWhenRefsDisagree(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, webChart)
	writeTree(t, root, map[string]string{"defaults/web.yaml": "greeting: shared\n"})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: gitops, Path: "charts/web", Helm: &application.HelmSource{ValueFiles: []string{"$shared/defaults/web.yaml"}}},
		{RepoURL: gitops, Ref: "shared"},
		{RepoURL: "https://github.com/example/other", Ref: "other"},
	}
	_, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion})
	if err == nil || !errors.Is(err, errUnrenderable) || !strings.Contains(err.Error(), "--repo-url") {
		t.Errorf("want a refusal pointing at --repo-url, got %v", err)
	}
	rendered, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion, RepoURL: gitops})
	manifests := rendered.Manifests
	if err != nil || len(manifests) != 1 || !strings.Contains(manifests[0].Content, "greeting: shared") {
		t.Errorf("with --repo-url: manifests = %+v, err = %v", manifests, err)
	}
}

// TestRenderNeedsRepoURLForPathWhenRefsDisagree pins that with ref
// sources on different repositories and none named values, a path source
// is refused with a pointer to --repo-url rather than read from the
// checkout, is skipped only when asked, and renders once --repo-url says
// the checkout is its repository.
func TestRenderNeedsRepoURLForPathWhenRefsDisagree(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, webChart)
	other := "https://github.com/example/other"
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: other, Path: "charts/web"},
		{RepoURL: gitops, Ref: "shared"},
		{RepoURL: other, Ref: "other"},
	}
	_, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion})
	if err == nil || !errors.Is(err, errUnrenderable) || !strings.Contains(err.Error(), "--repo-url") {
		t.Errorf("want a refusal pointing at --repo-url, got %v", err)
	}
	rendered, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion, SkipUnrenderable: true})
	manifests, skipped := rendered.Manifests, rendered.Skipped
	if err != nil || len(manifests) != 0 || len(skipped) != 1 || skipped[0].Source != other+" path charts/web" {
		t.Errorf("with --skip-unrenderable: manifests = %+v, skipped = %+v, err = %v", manifests, skipped, err)
	}
	rendered, err = Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion, RepoURL: other})
	manifests = rendered.Manifests
	if err != nil || len(manifests) != 1 {
		t.Errorf("with --repo-url: manifests = %+v, err = %v", manifests, err)
	}
}

func TestRenderRefusesRefWithoutFile(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, webChart)
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: gitops, Path: "charts/web", Helm: &application.HelmSource{ValueFiles: []string{"$values"}}},
		{RepoURL: gitops, Ref: "values"},
	}
	_, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion})
	if err == nil || !errors.Is(err, errUnrenderable) || !strings.Contains(err.Error(), "no file follows the ref") {
		t.Errorf("want a refusal of a bare $values, got %v", err)
	}
}

// TestRenderIgnoresMissingValueFilesWhenAsked pins ArgoCD's
// helm.ignoreMissingValueFiles: a missing file, from the chart or a ref, is
// dropped instead of failing.
func TestRenderIgnoresMissingValueFilesWhenAsked(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, webChart)
	writeTree(t, root, map[string]string{"charts/web/values-stage.yaml": "greeting: hi\n"})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: gitops, Path: "charts/web", Helm: &application.HelmSource{
			ValueFiles:              []string{"values-stage.yaml", "values-missing.yaml", "$values/apps/web/missing.yaml"},
			IgnoreMissingValueFiles: true,
		}},
		{RepoURL: gitops, Ref: "values"},
	}
	rendered, err := Render(app, Options{Root: root, KubeVersion: helm.DefaultKubeVersion})
	manifests := rendered.Manifests
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 || !strings.Contains(manifests[0].Content, "greeting: hi") {
		t.Errorf("manifests = %+v, want the file that exists applied", manifests)
	}
}

// TestValueFiles pins that $<ref>/ names the checkout and any other entry
// the chart's own directory, which for a pulled chart is the chart, and
// that every file must exist.
func TestValueFiles(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"apps/web/values.yaml":         "a: 1\n",
		"charts/web/values-stage.yaml": "a: 2\n",
		"charts/shared/values.yaml":    "a: 3\n",
	})
	chartDir := filepath.Join(root, "charts", "web")
	refs := map[string]*application.Source{"$values": {RepoURL: gitops, Ref: "values"}}
	source := &application.Source{Helm: &application.HelmSource{ValueFiles: []string{"$values/apps/web/values.yaml", "values-stage.yaml", "../shared/values.yaml"}}}
	got, err := valueFiles(source, chartDir, refs, checkoutRepo{url: gitops}, Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(root, "apps/web/values.yaml"), filepath.Join(chartDir, "values-stage.yaml"), filepath.Join(root, "charts/shared/values.yaml")}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("valueFiles() = %v, want %v", got, want)
	}
	if got, err := valueFiles(&application.Source{}, chartDir, refs, checkoutRepo{url: gitops}, Options{Root: root}); err != nil || len(got) != 0 {
		t.Errorf("valueFiles() without helm = %v, %v", got, err)
	}
	source.Helm.ValueFiles = []string{"missing.yaml"}
	if _, err := valueFiles(source, chartDir, refs, checkoutRepo{url: gitops}, Options{Root: root}); err == nil {
		t.Error("a missing file must be an error")
	}
}

// TestValueFilesFromRefRepos pins where a $<ref>/ entry is read from when
// RefRepos has the repository of its ref source: the directory given for
// it, under any URL of the repository, even while nothing says which
// repository the checkout is of. Without one, the entry is refused as
// before.
func TestValueFilesFromRefRepos(t *testing.T) {
	root, releasesDir := t.TempDir(), t.TempDir()
	writeTree(t, root, map[string]string{"apps/web/values.yaml": "a: 1\n"})
	writeTree(t, releasesDir, map[string]string{
		"apps/web/values.yaml":  "a: 2\n",
		"apps/web/version.yaml": "a: 3\n",
	})
	refs := map[string]*application.Source{
		"$apps":     {RepoURL: gitops, Ref: "apps"},
		"$versions": {RepoURL: releases, Ref: "versions"},
	}
	inCheckout := []string{filepath.Join(root, "apps/web/values.yaml")}
	inRefRepo := []string{filepath.Join(releasesDir, "apps/web/version.yaml")}
	tests := []struct {
		name          string
		file          string
		ignoreMissing bool
		checkout      checkoutRepo
		refRepos      map[string]string
		want          []string
		wantErr       error
		wantMessage   string
	}{
		{
			name:     "ref repo given",
			file:     "$versions/apps/web/version.yaml",
			checkout: checkoutRepo{url: gitops},
			refRepos: map[string]string{releases: releasesDir},
			want:     inRefRepo,
		},
		{
			name:     "ref repo given by its ssh url",
			file:     "$versions/apps/web/version.yaml",
			checkout: checkoutRepo{url: gitops},
			refRepos: map[string]string{"git@github.com:Example/Releases.git": releasesDir},
			want:     inRefRepo,
		},
		{
			name:     "ref repo given while the checkout is ambiguous",
			file:     "$versions/apps/web/version.yaml",
			checkout: checkoutRepo{ambiguous: true},
			refRepos: map[string]string{releases: releasesDir},
			want:     inRefRepo,
		},
		{
			name:     "ref source from the checkout's repository",
			file:     "$apps/apps/web/values.yaml",
			checkout: checkoutRepo{url: gitops},
			refRepos: map[string]string{releases: releasesDir},
			want:     inCheckout,
		},
		{
			name:        "file missing from the ref repo",
			file:        "$versions/apps/web/missing.yaml",
			checkout:    checkoutRepo{url: gitops},
			refRepos:    map[string]string{releases: releasesDir},
			wantErr:     fs.ErrNotExist,
			wantMessage: "valueFiles entry $versions/apps/web/missing.yaml: ",
		},
		{
			name:          "file missing from the ref repo and ignored",
			file:          "$versions/apps/web/missing.yaml",
			ignoreMissing: true,
			checkout:      checkoutRepo{url: gitops},
			refRepos:      map[string]string{releases: releasesDir},
		},
		{
			name:        "no ref repo given",
			file:        "$versions/apps/web/version.yaml",
			checkout:    checkoutRepo{url: gitops},
			wantErr:     errUnrenderable,
			wantMessage: `valueFiles entry $versions/apps/web/version.yaml cannot be rendered: ref "versions" names repository ` + releases + ", which is not the checkout's " + gitops,
		},
		{
			name:        "ref repo given for another repository",
			file:        "$versions/apps/web/version.yaml",
			checkout:    checkoutRepo{url: gitops},
			refRepos:    map[string]string{"https://github.com/example/other": releasesDir},
			wantErr:     errUnrenderable,
			wantMessage: "which is not the checkout's " + gitops,
		},
		{
			name:        "no ref repo given while the checkout is ambiguous",
			file:        "$apps/apps/web/values.yaml",
			checkout:    checkoutRepo{ambiguous: true},
			refRepos:    map[string]string{releases: releasesDir},
			wantErr:     errUnrenderable,
			wantMessage: "valueFiles entry $apps/apps/web/values.yaml cannot be rendered: " + application.ErrAmbiguousCheckout.Error() + "; pass --repo-url",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := &application.Source{Helm: &application.HelmSource{ValueFiles: []string{tt.file}, IgnoreMissingValueFiles: tt.ignoreMissing}}
			got, err := valueFiles(source, filepath.Join(root, "charts", "web"), refs, tt.checkout, Options{Root: root, RefRepos: tt.refRepos})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("valueFiles() error = %v, want %v", err, tt.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), tt.wantMessage) {
				t.Errorf("valueFiles() error = %v, want it to say %q", err, tt.wantMessage)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("valueFiles() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEscapeSetValue(t *testing.T) {
	tests := []struct {
		name, value, want string
	}{
		{name: "no comma", value: "plain", want: "plain"},
		{name: "empty", value: "", want: ""},
		{name: "comma", value: "a,b", want: `a\,b`},
		{name: "escaped comma", value: `a\,b`, want: `a\,b`},
		{name: "list", value: "{a,b}", want: "{a,b}"},
		{name: "unclosed list", value: "{a,b", want: `{a\,b`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := escapeSetValue(tt.value); got != tt.want {
				t.Errorf("escapeSetValue(%q) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}

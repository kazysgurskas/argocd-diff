package helm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeChart writes a one-template chart that prints its values and the
// Kubernetes version it is rendered for.
func writeChart(t *testing.T, kubeVersion string) string {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"Chart.yaml":  "apiVersion: v2\nname: tiny\nversion: 0.1.0\nkubeVersion: " + kubeVersion + "\n",
		"values.yaml": "greeting: hello\nnested:\n  a: 1\n  b: 2\n",
		"templates/configmap.yaml": `apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}
  namespace: {{ .Release.Namespace }}
data:
  greeting: {{ .Values.greeting }}
  a: {{ .Values.nested.a | quote }}
  b: {{ .Values.nested.b | quote }}
  kube: {{ .Capabilities.KubeVersion.Version }}
`,
	})
	return dir
}

func writeValues(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRenderMergesValueFilesInOrder(t *testing.T) {
	chart := writeChart(t, `""`)
	first := writeValues(t, "greeting: hi\nnested:\n  a: 10\n")
	second := writeValues(t, "nested:\n  b: 20\n")

	out, err := Render(chart, RenderOptions{Release: "rel", Namespace: "ns", KubeVersion: "1.35.6", ValueFiles: []string{first, second}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"name: rel", "namespace: ns",
		"greeting: hi", `a: "10"`, `b: "20"`,
		"kube: v1.35.6",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// TestRenderAppliesValuesInHelmOrder checks the order in which `helm
// template` applies values: the value files, then the inline values, then
// --set, --set-string and --set-file. Each one overrides what came before.
// A --set value is typed, and a --set-string value stays a string.
func TestRenderAppliesValuesInHelmOrder(t *testing.T) {
	chart := t.TempDir()
	writeFiles(t, chart, map[string]string{
		"Chart.yaml": "apiVersion: v2\nname: values\nversion: 0.1.0\n",
		"templates/values.yaml": `apiVersion: v1
kind: ConfigMap
metadata:
  name: values
data:
  values: |
    {{- toYaml .Values | nindent 4 }}
`,
	})
	file := writeValues(t, "a: file\nb: file\nc: file\nd: file\ne: file\n")
	content := writeValues(t, "from-file")
	out, err := Render(chart, RenderOptions{
		Release: "rel", Namespace: "ns", KubeVersion: DefaultKubeVersion,
		ValueFiles: []string{file},
		Values:     "b: inline\nc: inline\nd: inline\ne: inline\n",
		Set:        []string{"c=set", "d=set", "e=set", "count=10", `list=x\,y`},
		SetString:  []string{"d=10", "e=string"},
		SetFile:    []string{"e=" + content},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"a: file", "b: inline", "c: set", `d: "10"`, "e: from-file",
		"count: 10", "list: x,y",
	} {
		if !strings.Contains(out+"\n", "\n    "+want+"\n") {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// TestRenderReadsValuesAsHelmDoes checks that value files and inline
// values are read with Helm's own parser, so a chart renders the same
// output that `helm template` renders for ArgoCD: YAML 1.1 booleans such as
// off are booleans, numbers are floats and print the way Go prints a
// float64, and the documents of a multi-document file are merged.
func TestRenderReadsValuesAsHelmDoes(t *testing.T) {
	chart := t.TempDir()
	writeFiles(t, chart, map[string]string{
		"Chart.yaml": "apiVersion: v2\nname: values\nversion: 0.1.0\n",
		"templates/values.yaml": `apiVersion: v1
kind: ConfigMap
metadata:
  name: values
data:
  enabled: {{ .Values.enabled | quote }}
  large: {{ .Values.large | quote }}
  first: {{ .Values.first | quote }}
  second: {{ .Values.second | quote }}
`,
	})
	file := writeValues(t, "enabled: off\nfirst: one\n---\nsecond: two\n")
	out, err := Render(chart, RenderOptions{
		Release: "rel", Namespace: "ns", KubeVersion: DefaultKubeVersion,
		ValueFiles: []string{file},
		Values:     "large: 3000000000\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`enabled: "false"`, `large: "3e+09"`, `first: "one"`, `second: "two"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestRenderRejectsMalformedValues(t *testing.T) {
	chart := writeChart(t, `""`)
	tests := []struct {
		name string
		opts RenderOptions
	}{
		{name: "values that are not a map", opts: RenderOptions{Values: "- a\n- b\n"}},
		{name: "a --set pair without a value", opts: RenderOptions{Set: []string{"a"}}},
		{name: "a --set-file that does not exist", opts: RenderOptions{SetFile: []string{"a=" + filepath.Join(t.TempDir(), "missing")}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := tt.opts
			opts.Release, opts.Namespace, opts.KubeVersion = "rel", "ns", DefaultKubeVersion
			if _, err := Render(chart, opts); err == nil {
				t.Error("expected an error")
			}
		})
	}
}

// TestRenderAddsAPIVersions checks that APIVersions are added to a chart's
// .Capabilities.APIVersions, next to the Kubernetes API versions that Helm
// knows, in both the group/version and the group/version/Kind form.
func TestRenderAddsAPIVersions(t *testing.T) {
	chart := t.TempDir()
	writeFiles(t, chart, map[string]string{
		"Chart.yaml": "apiVersion: v2\nname: capabilities\nversion: 0.1.0\n",
		"templates/configmap.yaml": `apiVersion: v1
kind: ConfigMap
metadata:
  name: capabilities
data:
  apps: {{ .Capabilities.APIVersions.Has "apps/v1" | quote }}
  monitoring: {{ .Capabilities.APIVersions.Has "monitoring.coreos.com/v1" | quote }}
  serviceMonitor: {{ .Capabilities.APIVersions.Has "monitoring.coreos.com/v1/ServiceMonitor" | quote }}
`,
	})
	tests := []struct {
		name        string
		apiVersions []string
		want        []string
	}{
		{
			name: "none",
			want: []string{`apps: "true"`, `monitoring: "false"`, `serviceMonitor: "false"`},
		},
		{
			name:        "group/version",
			apiVersions: []string{"monitoring.coreos.com/v1"},
			want:        []string{`apps: "true"`, `monitoring: "true"`, `serviceMonitor: "false"`},
		},
		{
			name:        "group/version/Kind",
			apiVersions: []string{"monitoring.coreos.com/v1/ServiceMonitor"},
			want:        []string{`apps: "true"`, `monitoring: "false"`, `serviceMonitor: "true"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := Render(chart, RenderOptions{Release: "rel", Namespace: "ns", KubeVersion: DefaultKubeVersion, APIVersions: tt.apiVersions})
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.want {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in:\n%s", want, out)
				}
			}
		})
	}
}

func TestRenderRejectsIncompatibleKubeVersion(t *testing.T) {
	chart := writeChart(t, `">=1.40.0"`)
	_, err := Render(chart, RenderOptions{Release: "rel", Namespace: "ns", KubeVersion: "1.35.6"})
	if err == nil || !strings.Contains(err.Error(), "--kube-version") {
		t.Errorf("want an error that says to pass --kube-version, got %v", err)
	}
}

func TestRenderRejectsMalformedKubeVersion(t *testing.T) {
	chart := writeChart(t, `""`)
	if _, err := Render(chart, RenderOptions{Release: "rel", Namespace: "ns", KubeVersion: "latest"}); err == nil {
		t.Error("expected an error for a version that is not X.Y.Z")
	}
}

// TestRenderChecksTheValuesSchema checks that values that do not match the
// chart's values.schema.json file fail the render, unless
// SkipSchemaValidation is set.
func TestRenderChecksTheValuesSchema(t *testing.T) {
	chart := t.TempDir()
	writeFiles(t, chart, map[string]string{
		"Chart.yaml":               "apiVersion: v2\nname: web\nversion: 0.1.0\n",
		"values.schema.json":       `{"properties": {"replicas": {"type": "integer"}}}`,
		"templates/configmap.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: web\ndata:\n  replicas: {{ .Values.replicas }}\n",
	})
	opts := RenderOptions{Release: "rel", Namespace: "ns", KubeVersion: DefaultKubeVersion, Values: "replicas: many\n"}
	if _, err := Render(chart, opts); err == nil || !strings.Contains(err.Error(), "schema") {
		t.Errorf("Render() error = %v, want a schema violation", err)
	}
	opts.SkipSchemaValidation = true
	out, err := Render(chart, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "replicas: many") {
		t.Errorf("the value was not applied:\n%s", out)
	}
}

// TestRenderIncludesHooksAndCRDs checks that the stream holds what `helm
// template --include-crds` prints: the chart's CRDs and resources, then its
// hooks, each headed by its source. Test hooks and CRDs are left out only
// when the options ask for it.
func TestRenderIncludesHooksAndCRDs(t *testing.T) {
	chart := t.TempDir()
	writeFiles(t, chart, map[string]string{
		"Chart.yaml":               "apiVersion: v2\nname: hooked\nversion: 0.1.0\n",
		"crds/crd.yaml":            "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\n",
		"templates/configmap.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\n",
		"templates/migrate.yaml": `apiVersion: batch/v1
kind: Job
metadata:
  name: {{ .Release.Name }}-migrate
  annotations:
    helm.sh/hook: post-upgrade
`,
		"templates/tests/connection.yaml": `apiVersion: v1
kind: Pod
metadata:
  name: {{ .Release.Name }}-test
  annotations:
    helm.sh/hook: test
`,
	})
	const (
		crd       = "name: widgets.example.com"
		resource  = "name: rel\n"
		hook      = "# Source: hooked/templates/migrate.yaml\napiVersion: batch/v1\nkind: Job\nmetadata:\n  name: rel-migrate"
		testHook  = "# Source: hooked/templates/tests/connection.yaml"
		separator = "\n---\n"
	)
	tests := []struct {
		name          string
		opts          RenderOptions
		want, without []string
	}{
		{
			name: "everything by default",
			want: []string{crd, resource, hook, testHook},
		},
		{
			name:    "without test hooks",
			opts:    RenderOptions{SkipTests: true},
			want:    []string{crd, resource, hook},
			without: []string{testHook},
		},
		{
			name:    "without CRDs",
			opts:    RenderOptions{SkipCRDs: true},
			want:    []string{resource, hook, testHook},
			without: []string{crd},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := tt.opts
			opts.Release, opts.Namespace, opts.KubeVersion = "rel", "ns", DefaultKubeVersion
			out, err := Render(chart, opts)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.want {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in:\n%s", want, out)
				}
			}
			for _, unwanted := range tt.without {
				if strings.Contains(out, unwanted) {
					t.Errorf("unexpected %q in:\n%s", unwanted, out)
				}
			}
			if strings.Index(out, hook) < strings.Index(out, resource) {
				t.Errorf("hooks come before the resources in:\n%s", out)
			}
			if !strings.Contains(out, separator+"# Source: hooked/templates/migrate.yaml") {
				t.Errorf("the hook is not a document of its own in:\n%s", out)
			}
		})
	}
}

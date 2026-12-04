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

// TestRenderIncludesHooksAndCRDs pins that the stream holds what `helm
// template --include-crds` prints: the chart's CRDs and resources, then its
// hooks, each headed by its source, with test hooks and CRDs left out only
// when asked.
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

package hydrate

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const stream = `---
# Source: web/templates/deployment.yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: shop
  annotations:
    note: 'a line with --- in the middle is kept'
spec:
  replicas: 2
---
apiVersion: v1
kind: Namespace
metadata:
  name: shop
---
apiVersion: batch/v1
kind: Job
metadata:
  generateName: migrate-
  namespace: shop
---
# A document without a kind is skipped.
metadata:
  name: nothing
---
apiVersion: v1
kind: ConfigMap
metadata:
  namespace: shop
---
apiVersion: v1
kind: Secret
metadata:
  name: web-env
  namespace: shop
type: Opaque
data:
  password: cGFzc3dvcmQ=
stringData:
  token: plain
`

func TestParseManifestsSplitsAndIdentifies(t *testing.T) {
	manifests, err := parseManifests(stream, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []Manifest{
		{Kind: "Deployment", Name: "web", Namespace: "shop"},
		{Kind: "Namespace", Name: "shop"},
		{Kind: "Job", Name: "migrate-generated", Namespace: "shop"},
		{Kind: "Secret", Name: "web-env", Namespace: "shop"},
	}
	if len(manifests) != len(want) {
		t.Fatalf("got %d manifests, want %d: %+v", len(manifests), len(want), manifests)
	}
	for i, w := range want {
		got := manifests[i]
		if got.Kind != w.Kind || got.Name != w.Name || got.Namespace != w.Namespace {
			t.Errorf("manifest %d = %s %s/%s, want %s %s/%s", i, got.Kind, got.Namespace, got.Name, w.Kind, w.Namespace, w.Name)
		}
		if !strings.HasPrefix(got.Content, "---\n") || !strings.HasSuffix(got.Content, "\n") || strings.HasSuffix(got.Content, "\n\n") {
			t.Errorf("manifest %d content is not one document ending in a single newline: %q", i, got.Content)
		}
	}
	// A document that is not a Secret is kept as written, comment included.
	deployment := "---\n# Source: web/templates/deployment.yaml\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: shop\n  annotations:\n    note: 'a line with --- in the middle is kept'\nspec:\n  replicas: 2\n"
	if manifests[0].Content != deployment {
		t.Errorf("deployment rewritten:\n%s", manifests[0].Content)
	}
}

func TestParseManifestsRedactsSecrets(t *testing.T) {
	manifests, err := parseManifests(stream, nil)
	if err != nil {
		t.Fatal(err)
	}
	secret := manifests[len(manifests)-1].Content
	for _, leaked := range []string{"cGFzc3dvcmQ=", "plain"} {
		if strings.Contains(secret, leaked) {
			t.Errorf("secret value %q leaked:\n%s", leaked, secret)
		}
	}
	for _, kept := range []string{"password: '***REDACTED***'", "token: '***REDACTED***'", "type: Opaque"} {
		if !strings.Contains(secret, kept) {
			t.Errorf("missing %q in:\n%s", kept, secret)
		}
	}
}

// TestParseManifestsAcceptsRepeatedKeys checks that a repeated key does not
// cause the render to fail, and that neither of its values is shown for a
// Secret.
func TestParseManifestsAcceptsRepeatedKeys(t *testing.T) {
	const labels = "metadata:\n  name: web\n  labels:\n    app: web\n    app: shop\n"
	manifests, err := parseManifests("---\napiVersion: v1\nkind: ConfigMap\n"+labels+
		"---\napiVersion: v1\nkind: Secret\n"+labels+"stringData:\n  token: hunter2\n  token: hunter3\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 2 {
		t.Fatalf("parsed %d manifests, want 2", len(manifests))
	}
	want := "---\napiVersion: v1\nkind: Secret\nmetadata:\n    labels:\n        app: shop\n    name: web\nstringData:\n    token: '***REDACTED***'\n"
	if got := manifests[1].Content; got != want {
		t.Errorf("secret:\n%s\nwant:\n%s", got, want)
	}
}

// TestParseManifestsRedactsSecretsWithAKey checks the redaction with a
// redaction key. Each value becomes a short HMAC. With the same redaction
// key, a value shows as changed only when it changed. The same value in
// another Secret or under another key looks different, and the value
// itself is never shown.
func TestParseManifestsRedactsSecretsWithAKey(t *testing.T) {
	secret := func(name, key, value string) string {
		return "---\napiVersion: v1\nkind: Secret\nmetadata:\n  name: " + name + "\n  namespace: shop\nstringData:\n  " + key + ": " + value + "\n"
	}
	redacted := func(redactionKey []byte, doc string) string {
		t.Helper()
		manifests, err := parseManifests(doc, redactionKey)
		if err != nil {
			t.Fatal(err)
		}
		_, value, _ := strings.Cut(manifests[0].Content, "stringData:\n")
		return strings.TrimSpace(value)
	}
	key, other := []byte("one key"), []byte("another key")
	base := redacted(key, secret("web", "password", "hunter2"))

	if !regexp.MustCompile(`^password: '\*\*\*REDACTED:[0-9a-f]{8}\*\*\*'$`).MatchString(base) {
		t.Errorf("redacted value = %q, want an 8-digit HMAC", base)
	}
	if strings.Contains(base, "hunter2") {
		t.Errorf("the value leaked: %q", base)
	}
	for _, tt := range []struct {
		name string
		got  string
		same bool
	}{
		{name: "the same value", got: redacted(key, secret("web", "password", "hunter2")), same: true},
		{name: "a changed value", got: redacted(key, secret("web", "password", "hunter3"))},
		{name: "the same value in another Secret", got: redacted(key, secret("api", "password", "hunter2"))},
		{name: "the same value with another key", got: redacted(other, secret("web", "password", "hunter2"))},
	} {
		if (tt.got == base) != tt.same {
			t.Errorf("%s: %q against %q, want same = %v", tt.name, tt.got, base, tt.same)
		}
	}
	if got := redacted(nil, secret("web", "password", "hunter2")); got != "password: '***REDACTED***'" {
		t.Errorf("without a key: %q, want the plain placeholder", got)
	}
}

// TestParseManifestsExpandsLists checks that a list is replaced by the
// objects in it, as in ArgoCD, and that a Secret in a list is redacted in
// the same way as any other Secret.
func TestParseManifestsExpandsLists(t *testing.T) {
	const configMap = "---\napiVersion: v1\ndata:\n  a: b\nkind: ConfigMap\nmetadata:\n  name: a\n"
	tests := []struct {
		name string
		doc  string
		want []string
	}{
		{
			name: "a List without a name",
			doc: `apiVersion: v1
kind: List
items:
- {apiVersion: v1, kind: ConfigMap, metadata: {name: a}, data: {a: b}}
- {apiVersion: v1, kind: Namespace, metadata: {name: shop}}
`,
			want: []string{configMap, "---\napiVersion: v1\nkind: Namespace\nmetadata:\n  name: shop\n"},
		},
		{
			name: "a Secret in a List with a name",
			doc: `apiVersion: v1
kind: List
metadata: {name: secrets}
items:
- {apiVersion: v1, kind: Secret, metadata: {name: s}, stringData: {password: hunter2}}
`,
			want: []string{"---\napiVersion: v1\nkind: Secret\nmetadata:\n    name: s\nstringData:\n    password: '***REDACTED***'\n"},
		},
		{
			name: "a list of one kind",
			doc:  "{apiVersion: v1, kind: ConfigMapList, items: [{apiVersion: v1, kind: ConfigMap, metadata: {name: a}, data: {a: b}}]}",
			want: []string{configMap},
		},
		{
			name: "a list in a list",
			doc:  "{kind: List, items: [{kind: List, items: [{apiVersion: v1, kind: ConfigMap, metadata: {name: a}, data: {a: b}}]}]}",
			want: []string{configMap},
		},
		{
			name: "an anchor in another item, and an integer that a float would round",
			doc: `kind: List
items:
- {apiVersion: example.com/v1, kind: Widget, metadata: &meta {name: a}, id: 9007199254740993}
- {apiVersion: v1, kind: ConfigMap, metadata: *meta, data: {a: b}}
`,
			want: []string{"---\napiVersion: example.com/v1\nid: 9007199254740993\nkind: Widget\nmetadata:\n  name: a\n", configMap},
		},
		{name: "an empty list", doc: "{kind: List, items: []}"},
		{
			name: "an object whose items are not a sequence",
			doc:  "{apiVersion: example.com/v1, kind: Menu, metadata: {name: lunch}, items: {soup: 1}}",
			want: []string{"---\n{apiVersion: example.com/v1, kind: Menu, metadata: {name: lunch}, items: {soup: 1}}\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifests, err := parseManifests(tt.doc, nil)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, m := range manifests {
				got = append(got, m.Content)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestParseManifestsRejectsBadListItem(t *testing.T) {
	if _, err := parseManifests("{kind: List, items: [text]}", nil); err == nil {
		t.Error("expected an error for a list item that is not an object")
	}
}

func TestParseManifestsRejectsBadYAML(t *testing.T) {
	if _, err := parseManifests("---\nkind: [\n", nil); err == nil {
		t.Error("expected a parse error")
	}
}

func TestParseManifestsEmptyStream(t *testing.T) {
	manifests, err := parseManifests("", nil)
	if err != nil || len(manifests) != 0 {
		t.Errorf("got %v, %v for an empty stream", manifests, err)
	}
}

func TestManifestPath(t *testing.T) {
	tests := []struct {
		manifest Manifest
		want     string
	}{
		{Manifest{Kind: "Deployment", Name: "web", Namespace: "shop"}, "shop/Deployment/web.yaml"},
		{Manifest{Kind: "Namespace", Name: "shop"}, "Namespace/shop.yaml"},
		{Manifest{Kind: "ClusterRole", Name: "system:node"}, "ClusterRole/system-node.yaml"},
		{Manifest{Kind: "Ingress", Name: "www.example.com", Namespace: "a b"}, "a-b/Ingress/www-example-com.yaml"},
		{Manifest{Kind: "../../..", Name: "../up", Namespace: ".."}, "--/--------/---up.yaml"},
		{Manifest{APIVersion: `..\../v1`, Kind: "..", Name: "up", withGroup: true}, "--...-../up.yaml"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			if got := tt.manifest.Path(); got != tt.want {
				t.Errorf("Path() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestPlaceManifests checks how the objects of one Application get paths
// of their own. Only the last copy of a repeated object is kept, as ArgoCD
// does. Different objects that would share a path are distinguished by API
// group when their groups differ, and otherwise by a number.
func TestPlaceManifests(t *testing.T) {
	doc := func(apiVersion, kind, name, data string) string {
		meta := "  name: " + name
		if strings.HasSuffix(name, "-") {
			meta = "  generateName: " + name
		}
		return "---\napiVersion: " + apiVersion + "\nkind: " + kind + "\nmetadata:\n" + meta + "\n  namespace: shop\ndata: " + data + "\n"
	}
	type placed struct{ path, data string }
	tests := []struct {
		name     string
		stream   string
		want     []placed
		repeated []RepeatedResource
	}{
		{
			name:   "different objects keep their paths",
			stream: doc("v1", "ConfigMap", "a", "1") + doc("apps/v1", "Deployment", "a", "2"),
			want:   []placed{{"shop/ConfigMap/a.yaml", "1"}, {"shop/Deployment/a.yaml", "2"}},
		},
		{
			name:     "a repeated object keeps its last copy",
			stream:   doc("apps/v1", "Deployment", "web", "first") + doc("v1", "ConfigMap", "web", "c") + doc("apps/v1", "Deployment", "web", "last"),
			want:     []placed{{"shop/ConfigMap/web.yaml", "c"}, {"shop/Deployment/web.yaml", "last"}},
			repeated: []RepeatedResource{{Application: "app", Path: "shop/Deployment/web.yaml", Count: 2}},
		},
		{
			name:   "one kind in two groups",
			stream: doc("cert-manager.io/v1", "Certificate", "web", "1") + doc("example.com/v1", "Certificate", "web", "2"),
			want:   []placed{{"shop/Certificate.cert-manager.io/web.yaml", "1"}, {"shop/Certificate.example.com/web.yaml", "2"}},
		},
		{
			name:   "the core group keeps the plain kind",
			stream: doc("events.k8s.io/v1", "Event", "e", "1") + doc("v1", "Event", "e", "2"),
			want:   []placed{{"shop/Event.events.k8s.io/e.yaml", "1"}, {"shop/Event/e.yaml", "2"}},
		},
		{
			name:   "names that make one file name are numbered around taken ones",
			stream: doc("v1", "ConfigMap", "a.b", "1") + doc("v1", "ConfigMap", "a-b", "2") + doc("v1", "ConfigMap", "a-b-2", "3"),
			want:   []placed{{"shop/ConfigMap/a-b.yaml", "1"}, {"shop/ConfigMap/a-b-3.yaml", "2"}, {"shop/ConfigMap/a-b-2.yaml", "3"}},
		},
		{
			name:   "objects with only a generateName are never repeated",
			stream: doc("batch/v1", "Job", "migrate-", "1") + doc("batch/v1", "Job", "migrate-", "2"),
			want:   []placed{{"shop/Job/migrate-generated.yaml", "1"}, {"shop/Job/migrate-generated-2.yaml", "2"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifests, err := parseManifests(tt.stream, nil)
			if err != nil {
				t.Fatal(err)
			}
			kept, repeated := placeManifests("app", manifests)
			var got []placed
			for _, m := range kept {
				got = append(got, placed{filepath.ToSlash(m.Path()), strings.TrimSpace(m.Content[strings.Index(m.Content, "data: ")+len("data: "):])})
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("placed %+v, want %+v", got, tt.want)
			}
			if !slices.Equal(repeated, tt.repeated) {
				t.Errorf("repeated %+v, want %+v", repeated, tt.repeated)
			}
		})
	}
}

package hydrate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kazysgurskas/argocd-diff/internal/application"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRenderDirectory(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"b.yaml":         "kind: B\n",
		"a.yaml":         "---\nkind: A\n",
		"notes.txt":      "kind: Ignored\n",
		"sub/c.yaml":     "kind: C\n",
		"sub/deep/d.yml": "kind: D\n",
	})
	source := &application.Source{Path: root, Directory: &application.DirectorySource{}}

	flat, _, err := renderDirectory(source, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "---\nkind: A\n---\nkind: B"; flat != want {
		t.Errorf("without recurse:\n%q\nwant\n%q", flat, want)
	}

	source.Directory.Recurse = true
	deep, _, err := renderDirectory(source, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "---\nkind: A\n---\nkind: B\n---\nkind: C\n---\nkind: D"; deep != want {
		t.Errorf("with recurse:\n%q\nwant\n%q", deep, want)
	}
	if strings.Contains(deep, "Ignored") {
		t.Error("a file that is not .yaml, .yml or .json was included")
	}
}

// TestRenderDirectoryPicksFilesAsArgoCD checks that the files of a
// directory source are selected the way ArgoCD selects them. JSON files
// are read as well as YAML files. The exclude pattern is applied before
// the include pattern. Both are matched against the path below the source,
// where * matches a slash and {a,b} lists alternatives. A file with the
// skip marker is not read. Any extension is read when the extension filter
// is off. A YAML file that does not parse is skipped only when it is not a
// manifest.
func TestRenderDirectoryPicksFilesAsArgoCD(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"app/a.yaml":           "kind: A\n",
		"app/b.json":           `{"kind": "B"}`,
		"app/sub/c.yml":        "kind: C\n",
		"app/sub/skip.yaml":    "# +argocd:skip-file-rendering\nkind: Skipped\n",
		"app/values.yaml":      "{{ not yaml\n",
		"app/notes.txt":        "kind: Text\n",
		"app/test/fixture.yml": "kind: Fixture\n",
	})
	tests := []struct {
		name      string
		directory application.DirectorySource
		want      []string
	}{
		{name: "defaults", directory: application.DirectorySource{Recurse: true}, want: []string{"A", "B", "C", "Fixture"}},
		{name: "exclude", directory: application.DirectorySource{Recurse: true, Exclude: "test/*"}, want: []string{"A", "B", "C"}},
		{name: "include", directory: application.DirectorySource{Recurse: true, Include: "*.yml"}, want: []string{"C", "Fixture"}},
		{name: "include alternatives", directory: application.DirectorySource{Recurse: true, Include: "{a.yaml,*.json}"}, want: []string{"A", "B"}},
		{name: "exclude wins", directory: application.DirectorySource{Recurse: true, Include: "*.yml", Exclude: "test/*"}, want: []string{"C"}},
		{name: "a pattern that does not compile", directory: application.DirectorySource{Recurse: true, Include: "[a"}, want: nil},
		{name: "no extension filter", directory: application.DirectorySource{DisableExtensionFilter: true, Include: "*.txt"}, want: []string{"Text"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			directory := tt.directory
			source := &application.Source{Path: "app", Directory: &directory}
			stream, skipped, err := renderDirectory(source, Options{Root: root})
			if err != nil {
				t.Fatal(err)
			}
			if skipped != "" {
				t.Errorf("skipped = %q, want nothing", skipped)
			}
			var kinds []string
			for _, line := range strings.Split(stream, "\n") {
				if kind, ok := strings.CutPrefix(line, "kind: "); ok {
					kinds = append(kinds, kind)
				}
				if kind, ok := strings.CutPrefix(line, `{"kind": "`); ok {
					kinds = append(kinds, strings.TrimSuffix(kind, `"}`))
				}
			}
			if !slices.Equal(kinds, tt.want) {
				t.Errorf("kinds = %v, want %v, from:\n%s", kinds, tt.want, stream)
			}
		})
	}
}

// TestRenderDirectoryAcceptsRepeatedKeys checks that a manifest with a
// repeated key is read, as in ArgoCD.
func TestRenderDirectoryAcceptsRepeatedKeys(t *testing.T) {
	root := t.TempDir()
	const manifest = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: web\ndata:\n  a: one\n  a: two\n---\nkind: Second\n"
	writeTree(t, root, map[string]string{"app/web.yaml": manifest})
	source := &application.Source{Path: "app", Directory: &application.DirectorySource{}}
	stream, _, err := renderDirectory(source, Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if want := "---\n" + strings.TrimSpace(manifest); stream != want {
		t.Errorf("stream = %q, want %q", stream, want)
	}
}

// TestRenderDirectoryRefusesBadFiles checks what makes a directory source
// fail: a JSON file with more than one object, and a manifest that does
// not parse.
func TestRenderDirectoryRefusesBadFiles(t *testing.T) {
	for name, content := range map[string]string{
		"two.json":    `{"kind": "A"} {"kind": "B"}`,
		"broken.json": `{"kind": `,
		"broken.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: [\n",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeTree(t, root, map[string]string{"app/" + name: content})
			source := &application.Source{Path: "app", Directory: &application.DirectorySource{}}
			if _, _, err := renderDirectory(source, Options{Root: root}); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("want an error naming %s, got %v", name, err)
			}
		})
	}
}

// TestRenderDirectoryLeavesOutJsonnet checks that Jsonnet files, which are
// not evaluated here, are skipped and listed in the reason, while the
// other files still render.
func TestRenderDirectoryLeavesOutJsonnet(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"app/a.yaml":          "kind: A\n",
		"app/main.jsonnet":    "{}",
		"app/lib/x.jsonnet":   "{}",
		"app/lib/x.libsonnet": "{}",
	})
	source := &application.Source{Path: "app", Directory: &application.DirectorySource{Recurse: true}}
	stream, skipped, err := renderDirectory(source, Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if stream != "---\nkind: A" {
		t.Errorf("stream = %q, want the YAML file only", stream)
	}
	if want := "its Jsonnet files are not rendered: lib/x.jsonnet, main.jsonnet"; skipped != want {
		t.Errorf("skipped = %q, want %q", skipped, want)
	}
}

// TestRenderDirectoryFollowsSymbolicLinksInsideTheRepository checks that a
// symbolic link to a file in the checkout is read, that a link whose
// target is outside the checkout fails the render, and that a link whose
// target is missing is skipped.
func TestRenderDirectoryFollowsSymbolicLinksInsideTheRepository(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	writeTree(t, root, map[string]string{"app/a.yaml": "kind: A\n", "shared/b.yaml": "kind: B\n"})
	writeTree(t, outside, map[string]string{"secret.yaml": "kind: Secret\n"})
	link := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(root, "app", name)); err != nil {
			t.Fatal(err)
		}
	}
	link(filepath.Join(root, "shared", "b.yaml"), "b.yaml")
	link(filepath.Join(root, "missing.yaml"), "missing.yaml")
	source := &application.Source{Path: "app", Directory: &application.DirectorySource{}}
	stream, _, err := renderDirectory(source, Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if stream != "---\nkind: A\n---\nkind: B" {
		t.Errorf("stream = %q, want the file and the linked file", stream)
	}

	link(filepath.Join(outside, "secret.yaml"), "secret.yaml")
	if _, _, err := renderDirectory(source, Options{Root: root}); err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Errorf("want a refusal of the link that leaves the repository, got %v", err)
	}
}

func TestRenderDirectoryRejectsFile(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.yaml": "kind: A\n"})
	source := &application.Source{Path: filepath.Join(root, "a.yaml"), Directory: &application.DirectorySource{}}
	if _, _, err := renderDirectory(source, Options{}); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("want a 'not a directory' error, got %v", err)
	}
	source.Path = filepath.Join(root, "missing")
	if _, _, err := renderDirectory(source, Options{}); err == nil {
		t.Error("want an error for a missing directory")
	}
}

// TestRenderSkipsRefOnlySourceAndReadsBarePathAsDirectory checks that a
// source that only provides files through its ref renders nothing. It also
// checks that a path with neither a Chart.yaml nor a kustomization file is
// a directory of manifests, as ArgoCD detects it, even without a directory
// block.
func TestRenderSkipsRefOnlySourceAndReadsBarePathAsDirectory(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"dir/b.yaml":      "kind: ConfigMap\nmetadata:\n  name: b\n",
		"apps/web/a.yaml": "kind: ConfigMap\nmetadata:\n  name: a\n",
	})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: "https://github.com/example/gitops", Ref: "values"},
		{RepoURL: "https://github.com/example/gitops", Path: "dir", Directory: &application.DirectorySource{}},
		{RepoURL: "https://github.com/example/gitops", Path: "apps/web"},
	}
	rendered, err := Render(app, Options{Root: root})
	manifests := rendered.Manifests
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 2 || manifests[0].Name != "b" || manifests[1].Name != "a" {
		t.Errorf("manifests = %+v, want b then a", manifests)
	}
}

// TestRenderBuildsKustomization checks that a Kustomize source, detected
// by its kustomization file or by its kustomize block, is built with the
// block's settings applied.
func TestRenderBuildsKustomization(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"apps/k/kustomization.yaml": "resources:\n  - deploy.yaml\n",
		"apps/k/deploy.yaml":        "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: k\n",
	})
	var app application.Application
	app.Metadata.Name = "k"
	app.Spec.Source = &application.Source{RepoURL: "https://github.com/example/gitops", Path: "apps/k"}
	rendered, err := Render(app, Options{Root: root})
	manifests := rendered.Manifests
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 || manifests[0].Kind != "Deployment" || manifests[0].Name != "k" {
		t.Errorf("manifests = %+v, want the one Deployment", manifests)
	}

	app.Spec.Source.Kustomize = &application.KustomizeSource{NamePrefix: "stage-"}
	rendered, err = Render(app, Options{Root: root})
	manifests = rendered.Manifests
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 || manifests[0].Name != "stage-k" {
		t.Errorf("manifests = %+v, want the Deployment prefixed by the block", manifests)
	}
}

// TestRenderLeavesOutPluginSources checks that a plugin source, the only
// kind that is not rendered, is skipped and returned with the reason
// instead of being rejected.
func TestRenderLeavesOutPluginSources(t *testing.T) {
	var app application.Application
	app.Metadata.Name = "p"
	app.Spec.Source = &application.Source{RepoURL: "https://github.com/example/gitops", Path: "apps/p", Plugin: &application.PluginSource{}}
	rendered, err := Render(app, Options{Root: t.TempDir()})
	manifests, skipped := rendered.Manifests, rendered.Skipped
	if err != nil || len(manifests) != 0 {
		t.Errorf("manifests = %+v, err = %v; want none and nil", manifests, err)
	}
	want := []SkippedSource{{Application: "p", Source: "https://github.com/example/gitops path apps/p", Reason: "Plugin sources are not rendered"}}
	if !slices.Equal(skipped, want) {
		t.Errorf("skipped = %+v, want %+v", skipped, want)
	}
}

// TestRenderSkipsApplicationSet checks that an ApplicationSet is reported as
// skipped, so that it does not look unchanged.
func TestRenderSkipsApplicationSet(t *testing.T) {
	app := application.Application{Kind: "ApplicationSet"}
	app.Metadata.Name = "shops"
	rendered, err := Render(app, Options{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	want := []SkippedSource{{Application: "shops", Reason: "it is an ApplicationSet, which is not expanded into Applications"}}
	if !slices.Equal(rendered.Skipped, want) || len(rendered.Manifests) != 0 {
		t.Errorf("rendered %+v, want only %+v skipped", rendered, want)
	}
}

// TestRenderSkipsPathSourcesFromAnotherRepository checks that a path
// source, whether a directory or a chart, from a repository other than the
// values source's is not looked for in the checkout. It is skipped and
// returned with the reason, and the other sources still render. The
// repository is matched ignoring case and a .git suffix.
func TestRenderSkipsPathSourcesFromAnotherRepository(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"apps/web/a.yaml": "kind: ConfigMap\nmetadata:\n  name: a\n"})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: "https://github.com/example/ip-lists", Path: "kubernetes", Directory: &application.DirectorySource{}},
		{RepoURL: "https://github.com/example/charts", Path: "charts/web"},
		{RepoURL: "https://github.com/Example/gitops.git", Path: "apps/web", Directory: &application.DirectorySource{}},
		{RepoURL: "https://github.com/example/gitops", Ref: "values"},
	}

	rendered, err := Render(app, Options{Root: root})

	manifests, skipped := rendered.Manifests, rendered.Skipped
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 || manifests[0].Name != "a" {
		t.Errorf("manifests = %+v", manifests)
	}
	const reason = "its repository is not the checkout's, https://github.com/example/gitops"
	want := []SkippedSource{
		{Application: "web", Source: "https://github.com/example/ip-lists path kubernetes", Reason: reason},
		{Application: "web", Source: "https://github.com/example/charts path charts/web", Reason: reason},
	}
	if !slices.Equal(skipped, want) {
		t.Errorf("skipped = %+v, want %+v", skipped, want)
	}
}

// TestRenderReadsDirectorySourcesWithoutValuesSource checks that when an
// Application has no values source, such as one rendered from a hydrated
// branch, every directory source is read from the checkout, whatever its
// repository.
func TestRenderReadsDirectorySourcesWithoutValuesSource(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"apps/web/a.yaml": "kind: ConfigMap\nmetadata:\n  name: a\n"})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Source = &application.Source{RepoURL: "https://github.com/example/ip-lists", Path: "apps/web", Directory: &application.DirectorySource{}}
	rendered, err := Render(app, Options{Root: root})
	manifests := rendered.Manifests
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 || manifests[0].Name != "a" {
		t.Errorf("manifests = %+v", manifests)
	}
}

// TestRenderDirectoryResolvesAgainstRoot checks that source paths are
// relative to Options.Root, the checkout, and not to the working
// directory.
func TestRenderDirectoryResolvesAgainstRoot(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"apps/web/a.yaml": "kind: A\n"})
	source := &application.Source{Path: "apps/web", Directory: &application.DirectorySource{}}
	out, _, err := renderDirectory(source, Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if out != "---\nkind: A" {
		t.Errorf("got %q", out)
	}
	if _, _, err := renderDirectory(source, Options{}); err == nil {
		t.Error("with no Root the path is relative to the working directory, where apps/web does not exist")
	}
}

// TestRenderKeepsTheLastCopyOfARepeatedObject checks that an object that
// two sources both render is kept once, from the later source, as ArgoCD
// does, and is reported as repeated.
func TestRenderKeepsTheLastCopyOfARepeatedObject(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"apps/a/config.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: config\n  namespace: shop\ndata:\n  from: a\n",
		"apps/b/config.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: config\n  namespace: shop\ndata:\n  from: b\n",
	})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Sources = []*application.Source{
		{RepoURL: "https://github.com/example/gitops", Path: "apps/a", Directory: &application.DirectorySource{}},
		{RepoURL: "https://github.com/example/gitops", Path: "apps/b", Directory: &application.DirectorySource{}},
	}
	rendered, err := Render(app, Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if len(rendered.Manifests) != 1 || !strings.Contains(rendered.Manifests[0].Content, "from: b") {
		t.Errorf("manifests = %+v, want the copy from the later source", rendered.Manifests)
	}
	want := []RepeatedResource{{Application: "web", Path: "shop/ConfigMap/config.yaml", Count: 2}}
	if !slices.Equal(rendered.Repeated, want) {
		t.Errorf("repeated = %+v, want %+v", rendered.Repeated, want)
	}
}

// TestRenderReportsJsonnetAndRendersTheRest checks that a directory source
// with Jsonnet files is rendered from its other files and also reported as
// skipped, with the Jsonnet files listed.
func TestRenderReportsJsonnetAndRendersTheRest(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"apps/web/config.yaml":  "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: config\n",
		"apps/web/main.jsonnet": "{}",
	})
	var app application.Application
	app.Metadata.Name = "web"
	app.Spec.Source = &application.Source{RepoURL: "https://github.com/example/gitops", Path: "apps/web"}
	rendered, err := Render(app, Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if len(rendered.Manifests) != 1 || rendered.Manifests[0].Name != "config" {
		t.Errorf("manifests = %+v, want the ConfigMap", rendered.Manifests)
	}
	want := []SkippedSource{{Application: "web", Source: "https://github.com/example/gitops path apps/web", Reason: "its Jsonnet files are not rendered: main.jsonnet"}}
	if !slices.Equal(rendered.Skipped, want) {
		t.Errorf("skipped = %+v, want %+v", rendered.Skipped, want)
	}
}

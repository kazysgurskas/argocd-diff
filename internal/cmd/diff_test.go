package cmd

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kazysgurskas/argocd-diff/internal/diff"
	"github.com/kazysgurskas/argocd-diff/internal/hydrate"
)

func TestPRNumberFromRef(t *testing.T) {
	tests := map[string]int{
		"refs/pull/42/merge": 42,
		"refs/pull/7/head":   7,
		"refs/heads/master":  0,
		"refs/pull/x/merge":  0,
		"refs/pull/42":       0,
		"":                   0,
	}
	for ref, want := range tests {
		t.Run(ref, func(t *testing.T) {
			if got := prNumberFromRef(ref); got != want {
				t.Errorf("prNumberFromRef(%q) = %d, want %d", ref, got, want)
			}
		})
	}
}

func TestPRNumberFromEnv(t *testing.T) {
	t.Setenv("GITHUB_PR_NUMBER", "")
	t.Setenv("GITHUB_REF", "refs/pull/314228/merge")
	if got := prNumberFromEnv(); got != 314228 {
		t.Errorf("from GITHUB_REF: %d", got)
	}
	t.Setenv("GITHUB_PR_NUMBER", "9")
	if got := prNumberFromEnv(); got != 9 {
		t.Errorf("GITHUB_PR_NUMBER should win: %d", got)
	}
}

func TestApplicationsOf(t *testing.T) {
	base, head := t.TempDir(), t.TempDir()
	app := func(name, project, cluster string) string {
		return "---\napiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: " + name +
			"\nspec:\n  project: " + project + "\n  destination:\n    name: " + cluster + "\n"
	}
	if err := os.WriteFile(filepath.Join(base, "applications.yaml"), []byte(app("a", "prod", "c1")+app("gone", "prod", "c1")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(head, "applications.yaml"), []byte(app("a", "prod", "c2")+app("new", "stage", "c3")), 0o644); err != nil {
		t.Fatal(err)
	}
	apps, err := applicationsOf(base, "", head, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 3 || apps["a"].Cluster != "c2" || apps["gone"].Project != "prod" || apps["new"].Cluster != "c3" {
		t.Errorf("apps = %+v", apps)
	}
	// A tree without applications.yaml is fine. A file that is given
	// explicitly must exist.
	if apps, err := applicationsOf(t.TempDir(), "", t.TempDir(), ""); err != nil || len(apps) != 0 {
		t.Errorf("no files: %v %v", apps, err)
	}
	if _, err := applicationsOf(base, filepath.Join(base, "nope.yaml"), head, ""); err == nil {
		t.Error("explicit missing file should fail")
	}
}

// TestRootDiffsRenderedTrees checks --no-hydrate: two trees rendered
// earlier are diffed as they are, and the report and the summary are
// written.
func TestRootDiffsRenderedTrees(t *testing.T) {
	dir := t.TempDir()
	for side, replicas := range map[string]string{"base": "1", "head": "2"} {
		path := filepath.Join(dir, side, "web.stage.c1", "shop", "Deployment", "web.yaml")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		content := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: shop\nspec:\n  replicas: " + replicas + "\n"
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	html, summary := filepath.Join(dir, "diff.html"), filepath.Join(dir, "diff.md")

	root := New()
	root.SetOut(io.Discard)
	root.SetArgs([]string{"--no-hydrate", "--base", filepath.Join(dir, "base"), "--head", filepath.Join(dir, "head"), "--report", html, "--summary", summary})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(html)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), `<script type="application/json" id="diff-data">`) {
		t.Error("report lacks the embedded diff data")
	}
	md, err := os.ReadFile(summary)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(md), "**1 manifest changed**") {
		t.Errorf("summary:\n%s", md)
	}
}

// TestSkippedSources checks that the sources skipped in base and in head
// are merged into one sorted list. A source skipped on both sides for the
// same reason is listed once and marked for both sides.
func TestSkippedSources(t *testing.T) {
	plugin := hydrate.SkippedSource{Application: "web", Source: "https://github.com/example/gitops path apps/web", Reason: "Plugin sources are not rendered"}
	foreign := hydrate.SkippedSource{Application: "web", Source: "https://github.com/example/other path charts/web", Reason: "its repository is not the checkout's"}
	refs := hydrate.SkippedSource{Application: "jobs", Reason: "multiple sources have ref"}
	got := skippedSources([]hydrate.SkippedSource{plugin, refs}, []hydrate.SkippedSource{foreign, plugin})
	want := []diff.SkippedSource{
		{App: "jobs", Reason: refs.Reason, Base: true},
		{App: "web", Source: plugin.Source, Reason: plugin.Reason, Base: true, Head: true},
		{App: "web", Source: foreign.Source, Reason: foreign.Reason, Head: true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("skippedSources() = %+v, want %+v", got, want)
	}
	if got := skippedSources(nil, nil); len(got) != 0 {
		t.Errorf("skippedSources(nil, nil) = %+v, want none", got)
	}
}

// TestRepeatedResources checks that the objects rendered more than once in
// base and in head are merged into one sorted list. An object repeated the
// same number of times on both sides is listed once.
func TestRepeatedResources(t *testing.T) {
	config := hydrate.RepeatedResource{Application: "web", Path: "shop/ConfigMap/config.yaml", Count: 2}
	more := hydrate.RepeatedResource{Application: "web", Path: "shop/ConfigMap/config.yaml", Count: 3}
	job := hydrate.RepeatedResource{Application: "jobs", Path: "jobs/Job/migrate.yaml", Count: 2}
	got := repeatedResources([]hydrate.RepeatedResource{config, job}, []hydrate.RepeatedResource{more, config})
	want := []diff.RepeatedResource{
		{App: "jobs", Path: job.Path, Count: 2, Base: true},
		{App: "web", Path: config.Path, Count: 2, Base: true, Head: true},
		{App: "web", Path: config.Path, Count: 3, Head: true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("repeatedResources() = %+v, want %+v", got, want)
	}
}

// TestRootHintsNoHydrate checks the error for a rendered tree given without
// --no-hydrate: it mentions the flag.
func TestRootHintsNoHydrate(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "base", "app", "Kind", "x.yaml"), "kind: Kind\n")
	writeFile(t, filepath.Join(dir, "head", "app", "Kind", "x.yaml"), "kind: Kind\n")
	root := New()
	root.SetOut(io.Discard)
	root.SetArgs([]string{"--base", filepath.Join(dir, "base"), "--head", filepath.Join(dir, "head"), "--report", filepath.Join(dir, "diff.html")})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "--no-hydrate") {
		t.Errorf("want an error that names --no-hydrate, got %v", err)
	}
}

func writeFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestRootHydratesAndDiffsCheckouts checks the one-command form.
// --applications sets the Application file inside each checkout, its source
// paths are relative to that checkout, and the rendered trees are written
// under --rendered.
func TestRootHydratesAndDiffsCheckouts(t *testing.T) {
	dir := t.TempDir()
	for side, replicas := range map[string]string{"base": "1", "head": "2"} {
		root := filepath.Join(dir, side)
		writeFile(t, filepath.Join(root, "apps", "web", "deployment.yaml"),
			"apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: shop\nspec:\n  replicas: "+replicas+"\n")
		writeFile(t, filepath.Join(root, "manifests", "applications.yaml"),
			"apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: web.stage.c1\nspec:\n  project: stage\n  destination:\n    name: c1\n    namespace: shop\n  source:\n    repoURL: https://github.com/example/gitops\n    path: apps/web\n    directory: {}\n")
	}
	rendered := filepath.Join(dir, "rendered")
	html, summary := filepath.Join(dir, "diff.html"), filepath.Join(dir, "diff.md")
	// A file left by an earlier run. It must not appear in the diff.
	stale := filepath.Join(rendered, "head", "gone.stage.c1", "Kind", "x.yaml")
	writeFile(t, stale, "kind: Kind\nmetadata:\n  name: x\n")

	root := New()
	root.SetOut(io.Discard)
	root.SetArgs([]string{"--base", filepath.Join(dir, "base"), "--head", filepath.Join(dir, "head"),
		"--applications", "manifests/applications.yaml", "--rendered-dir", rendered, "--report", html, "--summary", summary})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("a stale file under --rendered survived")
	}
	md, err := os.ReadFile(summary)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"**1 manifest changed**", "| `web.stage.c1` | `stage` | `c1` |"} {
		if !strings.Contains(string(md), want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
	head, err := os.ReadFile(filepath.Join(rendered, "head", "web.stage.c1", "shop", "Deployment", "web.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(head), "replicas: 2") {
		t.Errorf("rendered head tree:\n%s", head)
	}
	if _, err := os.Stat(html); err != nil {
		t.Error(err)
	}
}

// TestRootReadsRefRepoOnBothSides checks that --ref-repo gives one checkout
// of another repository, that both base and head are rendered with it, and
// that without it a $<ref>/ value file from that repository fails the run.
func TestRootReadsRefRepoOnBothSides(t *testing.T) {
	dir := t.TempDir()
	writeChartCheckout(t, filepath.Join(dir, "base"), "1")
	writeChartCheckout(t, filepath.Join(dir, "head"), "2")
	releases := filepath.Join(dir, "releases")
	writeFile(t, filepath.Join(releases, "apps", "web", "version.yaml"), "tag: v2\n")
	rendered := filepath.Join(dir, "rendered")
	args := []string{"--base", filepath.Join(dir, "base"), "--head", filepath.Join(dir, "head"),
		"--rendered-dir", rendered, "--report", filepath.Join(dir, "diff.html")}

	root := New()
	root.SetOut(io.Discard)
	root.SetArgs(args)
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "which is not the checkout's") {
		t.Errorf("without --ref-repo: want a refusal of the ref from another repository, got %v", err)
	}

	root = New()
	root.SetOut(io.Discard)
	root.SetArgs(append(args, "--ref-repo", "https://github.com/example/releases="+releases))
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	for side, replicas := range map[string]string{"base": "1", "head": "2"} {
		configMap := readFile(t, filepath.Join(rendered, side, "web", "shop", "ConfigMap", "web.yaml"))
		for _, want := range []string{"tag: v2", `replicas: "` + replicas + `"`} {
			if !strings.Contains(configMap, want) {
				t.Errorf("%s: missing %q in:\n%s", side, want, configMap)
			}
		}
	}
}

func TestRootRefusesPerTreeApplicationsWhenHydrating(t *testing.T) {
	root := New()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"--base", t.TempDir(), "--head", t.TempDir(), "--head-applications", "x.yaml"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "--no-hydrate") {
		t.Errorf("want an error that says the flag needs --no-hydrate, got %v", err)
	}
}

// TestRootDefaultsToBaseAndHead checks the default paths: base/ and head/
// in the working directory, each with applications.yaml.
func TestRootDefaultsToBaseAndHead(t *testing.T) {
	dir := t.TempDir()
	for side, replicas := range map[string]string{"base": "1", "head": "2"} {
		writeFile(t, filepath.Join(dir, side, "apps", "web", "deployment.yaml"),
			"apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: shop\nspec:\n  replicas: "+replicas+"\n")
		writeFile(t, filepath.Join(dir, side, "applications.yaml"),
			"apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: web\nspec:\n  destination:\n    namespace: shop\n  source:\n    repoURL: https://github.com/example/gitops\n    path: apps/web\n    directory: {}\n")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()

	root := New()
	root.SetOut(io.Discard)
	root.SetArgs([]string{"--summary", "diff.md"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"diff.html", "diff.md"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Error(err)
		}
	}
}

// TestDeprecatedFlagsStillWork checks that the 1.0 names still work.
func TestDeprecatedFlagsStillWork(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "base", "app", "Kind", "x.yaml"), "kind: Kind\nmetadata:\n  name: x\n")
	writeFile(t, filepath.Join(dir, "head", "app", "Kind", "x.yaml"), "kind: Kind\nmetadata:\n  name: y\n")
	html := filepath.Join(dir, "old-name.html")
	root := New()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"--no-hydrate", "--base", filepath.Join(dir, "base"), "--head", filepath.Join(dir, "head"), "--output", html})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(html); err != nil {
		t.Error(err)
	}
}

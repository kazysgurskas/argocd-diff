package cmd

import (
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/pmezard/go-difflib/difflib"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	repo "helm.sh/helm/v4/pkg/repo/v1"
)

var update = flag.Bool("update", false, "rewrite the golden files under testdata/golden")

// smokeExample is the example in test/smoke: two checkouts of a GitOps
// repository, base/ and head/.
const smokeExample = "../../test/smoke/example"

// webappApplication is a template of an Application whose chart is pulled
// from a Helm repository. It takes the repository URL, the chart version
// and more helm settings, which must be indented to fit under helm.
const webappApplication = `---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: webapp.stage.cluster-1
spec:
  project: stage
  destination:
    name: cluster-1
    namespace: webapp
  source:
    repoURL: %s
    chart: webapp
    targetRevision: %s
    helm:
      releaseName: webapp
%s`

// webappHeadHelm is the settings that the head's webapp Application has
// under helm, besides its release name.
const webappHeadHelm = `      valuesObject:
        replicas: 3
      parameters:
        - name: image.tag
          value: 1.1.1
`

// TestRootMatchesGolden renders the smoke example end to end and compares
// the rendered trees and the Markdown summary with testdata/golden, so that
// any change to the rendered output shows up there as a diff to review.
// Each side also gets the webapp Application, whose chart is pulled from a
// Helm repository the test serves from testdata/charts: 0.1.0 for base and
// 0.2.0 for head, where valuesObject and parameters override the chart's
// values. The run declares the monitoring.coreos.com/v1 API, which the
// chart's ServiceMonitor needs. After an intended change, rewrite the golden
// files with
//
//	go test ./internal/cmd -run TestRootMatchesGolden -update
func TestRootMatchesGolden(t *testing.T) {
	for _, name := range []string{"HELM_CACHE_HOME", "HELM_CONFIG_HOME", "HELM_DATA_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	repoURL := serveCharts(t, filepath.Join("testdata", "charts"))
	dir := t.TempDir()
	webapp := map[string]struct{ version, helm string }{
		"base": {version: "0.1.0"},
		"head": {version: "0.2.0", helm: webappHeadHelm},
	}
	for side, settings := range webapp {
		checkout := filepath.Join(dir, side)
		if err := os.CopyFS(checkout, os.DirFS(filepath.Join(smokeExample, side))); err != nil {
			t.Fatal(err)
		}
		applications := filepath.Join(checkout, "applications.yaml")
		writeFile(t, applications, readFile(t, applications)+fmt.Sprintf(webappApplication, repoURL, settings.version, settings.helm))
	}

	out := filepath.Join(dir, "out")
	root := New()
	root.SetOut(io.Discard)
	root.SetArgs([]string{
		"--base", filepath.Join(dir, "base"), "--head", filepath.Join(dir, "head"),
		"--charts-dir", filepath.Join(dir, "charts"),
		"--api-versions", "monitoring.coreos.com/v1",
		"--rendered-dir", filepath.Join(out, "rendered"),
		"--report", filepath.Join(dir, "diff.html"),
		"--summary", filepath.Join(out, "diff.md"),
	})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	replaceRedactions(t, filepath.Join(out, "rendered"))
	checkGolden(t, filepath.Join("testdata", "golden"), out)
}

// redaction matches the text that replaces a Secret value: an HMAC with a
// key that is new on every run.
var redaction = regexp.MustCompile(`\*\*\*REDACTED:[0-9a-f]{8}\*\*\*`)

// replaceRedactions replaces the HMAC in every redacted Secret value under
// dir with a placeholder, so that the files are the same on every run.
// Whether a value changed still shows in the summary.
func replaceRedactions(t *testing.T, dir string) {
	t.Helper()
	for path, content := range readTree(t, dir) {
		writeFile(t, filepath.Join(dir, filepath.FromSlash(path)), redaction.ReplaceAllString(content, "***REDACTED:hmac***"))
	}
}

// serveCharts packages every chart under dir into a Helm repository, serves
// it over HTTP until the test ends, and returns its URL.
func serveCharts(t testing.TB, dir string) string {
	t.Helper()
	repositoryDir := t.TempDir()
	server := httptest.NewServer(http.FileServer(http.Dir(repositoryDir)))
	t.Cleanup(server.Close)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		chart, err := loader.Load(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := chartutil.Save(chart, repositoryDir); err != nil {
			t.Fatal(err)
		}
	}
	index, err := repo.IndexDirectory(repositoryDir, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := index.WriteFile(filepath.Join(repositoryDir, "index.yaml"), 0o644); err != nil {
		t.Fatal(err)
	}
	return server.URL
}

// checkGolden compares every file under got with the file at the same path
// under golden, and reports files that only one of them has. With -update,
// it replaces golden with a copy of got instead.
func checkGolden(t *testing.T, golden, got string) {
	t.Helper()
	if *update {
		if err := os.RemoveAll(golden); err != nil {
			t.Fatal(err)
		}
		if err := os.CopyFS(golden, os.DirFS(got)); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, have := readTree(t, golden), readTree(t, got)
	for _, path := range slices.Sorted(maps.Keys(have)) {
		expected, ok := want[path]
		switch {
		case !ok:
			t.Errorf("%s is rendered but has no golden file", path)
		case have[path] != expected:
			t.Errorf("%s differs from its golden file:\n%s", path, unifiedDiff(expected, have[path]))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(want)) {
		if _, ok := have[path]; !ok {
			t.Errorf("%s has a golden file but is not rendered", path)
		}
	}
	if t.Failed() {
		t.Log("if the change is intended, rerun with -update and review the diff of testdata/golden")
	}
}

// readTree returns the content of every file under root, keyed by its
// slash-separated path relative to root.
func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := fs.WalkDir(os.DirFS(root), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		files[path] = readFile(t, filepath.Join(root, filepath.FromSlash(path)))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// unifiedDiff is the unified diff from the golden text want to the rendered
// text got.
func unifiedDiff(want, got string) string {
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        difflib.SplitLines(want),
		B:        difflib.SplitLines(got),
		FromFile: "golden",
		ToFile:   "rendered",
		Context:  3,
	})
	if err != nil {
		return err.Error()
	}
	return diff
}

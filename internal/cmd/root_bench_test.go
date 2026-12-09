package cmd

import (
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

// BenchmarkRoot times a whole run: both checkouts are hydrated and diffed,
// and the report and the summary are written. The checkouts hold a given
// number of Applications. A third of them are charts pulled from a Helm
// repository, a third are kustomizations and a third are directories of
// manifests. Head changes one Application in ten. The Helm repository is
// served from testdata/charts. Charts are cached in --charts-dir between
// runs, as in a CI job that caches that directory, so the timing does not
// include the download.
func BenchmarkRoot(b *testing.B) {
	for _, name := range []string{"HELM_CACHE_HOME", "HELM_CONFIG_HOME", "HELM_DATA_HOME"} {
		b.Setenv(name, b.TempDir())
	}
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	b.Cleanup(func() { slog.SetDefault(logger) })
	repoURL := serveCharts(b, filepath.Join("testdata", "charts"))

	for _, count := range []int{10, 100, 500} {
		b.Run(fmt.Sprintf("applications=%d", count), func(b *testing.B) {
			dir := b.TempDir()
			for _, side := range []string{"base", "head"} {
				writeBenchCheckout(b, filepath.Join(dir, side), count, repoURL, side == "head")
			}
			args := []string{
				"--base", filepath.Join(dir, "base"), "--head", filepath.Join(dir, "head"),
				"--charts-dir", filepath.Join(dir, "charts"),
				"--api-versions", "monitoring.coreos.com/v1",
				"--report", filepath.Join(dir, "diff.html"),
				"--summary", filepath.Join(dir, "diff.md"),
			}
			for b.Loop() {
				root := New()
				root.SetOut(io.Discard)
				root.SetArgs(args)
				if err := root.Execute(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// writeBenchCheckout writes a checkout at root with count Applications for
// BenchmarkRoot. The Applications cycle through three kinds of source: a
// chart from the Helm repository at repoURL, a kustomization over a shared
// base and a directory of manifests. When changed is set, one Application
// in ten is changed: the chart moves to its next version, the kustomization
// to a new image tag and the directory's ConfigMap to a new value.
func writeBenchCheckout(tb testing.TB, root string, count int, repoURL string, changed bool) {
	tb.Helper()
	writeFile(tb, filepath.Join(root, "bases", "api", "kustomization.yaml"), "resources:\n  - deployment.yaml\n")
	writeFile(tb, filepath.Join(root, "bases", "api", "deployment.yaml"), `apiVersion: apps/v1
kind: Deployment
metadata:
  name: api
spec:
  replicas: 2
  template:
    spec:
      containers:
        - name: api
          image: example/api:latest
`)
	var applications strings.Builder
	for i := range count {
		change := changed && i%10 == 0
		name := fmt.Sprintf("app-%d", i)
		var source string
		switch i % 3 {
		case 0:
			version := "0.1.0"
			if change {
				version = "0.2.0"
			}
			source = fmt.Sprintf("repoURL: %s\n    chart: webapp\n    targetRevision: %s\n    helm:\n      releaseName: webapp", repoURL, version)
		case 1:
			tag := "1.0.0"
			if change {
				tag = "1.1.0"
			}
			writeFile(tb, filepath.Join(root, "apps", name, "kustomization.yaml"),
				"resources:\n  - ../../bases/api\nimages:\n  - name: example/api\n    newTag: \""+tag+"\"\n")
			source = "repoURL: https://github.com/example/gitops\n    path: apps/" + name
		case 2:
			batch := "100"
			if change {
				batch = "200"
			}
			writeFile(tb, filepath.Join(root, "apps", name, "configmap.yaml"),
				"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: worker\ndata:\n  BATCH_SIZE: \""+batch+"\"\n")
			source = "repoURL: https://github.com/example/gitops\n    path: apps/" + name
		}
		fmt.Fprintf(&applications, `---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: %s
spec:
  project: default
  destination:
    name: cluster-1
    namespace: %s
  source:
    %s
`, name, name, source)
	}
	writeFile(tb, filepath.Join(root, "applications.yaml"), applications.String())
}

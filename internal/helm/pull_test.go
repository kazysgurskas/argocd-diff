package helm

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	repo "helm.sh/helm/v4/pkg/repo/v1"
)

func TestIsOCI(t *testing.T) {
	tests := map[string]bool{
		"oci://ghcr.io/stefanprodan/charts":                    true,
		"ghcr.io/stefanprodan/charts":                          true,
		"europe-west2-docker.pkg.dev/exampleco-systems/charts": true,
		"https://charts.jetstack.io":                           false,
		"http://charts.example.com/stable":                     false,
		"podinfo":                                              false,
	}
	for repoURL, want := range tests {
		t.Run(repoURL, func(t *testing.T) {
			if got := isOCI(repoURL); got != want {
				t.Errorf("isOCI(%q) = %v, want %v", repoURL, got, want)
			}
		})
	}
}

func TestPullRefusesUnknownRepository(t *testing.T) {
	if _, err := Pull(t.TempDir(), "ftp://charts", "web", "1.0.0"); err == nil {
		t.Error("expected an error for a repository that is neither http(s) nor OCI")
	}
}

// TestPullRefusesPathsOutsideTheCache checks that a chart name or a
// repository path that would put the chart outside the charts directory is
// rejected before anything is downloaded.
func TestPullRefusesPathsOutsideTheCache(t *testing.T) {
	for _, tt := range []struct{ repoURL, name string }{
		{"https://charts.example.com", "../web"},
		{"https://charts.example.com", ".."},
		{"https://charts.example.com/../../etc", "web"},
		{"ghcr.io/example/../../charts", "web"},
	} {
		if _, err := Pull(t.TempDir(), tt.repoURL, tt.name, "1.0.0"); err == nil {
			t.Errorf("Pull(%q, %q) should fail", tt.repoURL, tt.name)
		}
	}
}

func TestRepositoryDir(t *testing.T) {
	tests := map[string]string{
		"oci://ghcr.io/stefanprodan/charts":                    "oci/ghcr.io/stefanprodan/charts",
		"ghcr.io/stefanprodan/charts":                          "oci/ghcr.io/stefanprodan/charts",
		"europe-west2-docker.pkg.dev/exampleco-systems/charts": "oci/europe-west2-docker.pkg.dev/exampleco-systems/charts",
		"https://charts.jetstack.io":                           "https/charts.jetstack.io",
		"https://stefanprodan.github.io/podinfo/":              "https/stefanprodan.github.io/podinfo",
		"http://127.0.0.1:8080/charts":                         "http/127.0.0.1_8080/charts",
	}
	for repoURL, want := range tests {
		t.Run(repoURL, func(t *testing.T) {
			got, err := repositoryDir(repoURL)
			if err != nil {
				t.Fatal(err)
			}
			if got != filepath.FromSlash(want) {
				t.Errorf("repositoryDir(%q) = %q, want %q", repoURL, got, want)
			}
		})
	}
}

func TestIsExactVersion(t *testing.T) {
	tests := map[string]bool{
		"1.2.3":        true,
		"v1.2.3":       true,
		"1.2.3-rc.1":   true,
		"1.2.3+build5": true,
		"1.2":          false,
		"1.2.*":        false,
		"~1.2.3":       false,
		">=1.0.0 <2":   false,
		"":             false,
	}
	for version, want := range tests {
		t.Run(version, func(t *testing.T) {
			if got := isExactVersion(version); got != want {
				t.Errorf("isExactVersion(%q) = %v, want %v", version, got, want)
			}
		})
	}
}

// chartRepository is a Helm chart repository served over HTTP for a test.
type chartRepository struct {
	t      *testing.T
	dir    string
	server *httptest.Server
	// downloads counts the chart archives served.
	downloads atomic.Int32
}

// newChartRepository serves an empty chart repository until the test ends.
func newChartRepository(t *testing.T) *chartRepository {
	t.Helper()
	r := &chartRepository{t: t, dir: t.TempDir()}
	files := http.FileServer(http.Dir(r.dir))
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, ".tgz") {
			r.downloads.Add(1)
		}
		files.ServeHTTP(w, req)
	}))
	t.Cleanup(r.server.Close)
	return r
}

// add packages the chart web at version, with the given description, into
// the repository and rewrites the repository's index.
func (r *chartRepository) add(version, description string) {
	r.t.Helper()
	dir := r.t.TempDir()
	writeFiles(r.t, dir, map[string]string{
		"Chart.yaml": "apiVersion: v2\nname: web\nversion: " + version + "\ndescription: " + description + "\n",
	})
	chart, err := loader.Load(dir)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := chartutil.Save(chart, r.dir); err != nil {
		r.t.Fatal(err)
	}
	index, err := repo.IndexDirectory(r.dir, r.server.URL)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := index.WriteFile(filepath.Join(r.dir, "index.yaml"), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// pulled pulls web at version from the repository into chartsDir and
// returns the version and description of the chart it got, and its path.
func (r *chartRepository) pulled(chartsDir, version string) (gotVersion, description, path string) {
	r.t.Helper()
	path, err := Pull(chartsDir, r.server.URL, "web", version)
	if err != nil {
		r.t.Fatal(err)
	}
	metadata, err := chartutil.LoadChartfile(filepath.Join(path, "Chart.yaml"))
	if err != nil {
		r.t.Fatal(err)
	}
	return metadata.Version, metadata.Description, path
}

// TestPullKeepsChartsByRepositoryAndVersion checks the chart cache. An
// exact version is stored per repository and served from the cache once it
// is pulled. A range or no version is resolved on every pull and stored
// under the version it resolves to.
func TestPullKeepsChartsByRepositoryAndVersion(t *testing.T) {
	for _, name := range []string{"HELM_CACHE_HOME", "HELM_CONFIG_HOME", "HELM_DATA_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	chartsDir := t.TempDir()
	first, second := newChartRepository(t), newChartRepository(t)
	first.add("0.1.0", "first")
	first.add("0.2.0", "first")
	second.add("0.1.0", "second")

	host, err := url.Parse(first.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	version, description, path := first.pulled(chartsDir, "0.1.0")
	want := filepath.Join(chartsDir, "http", strings.ReplaceAll(host.Host, ":", "_"), "web", "0.1.0")
	if version != "0.1.0" || description != "first" || path != want {
		t.Errorf("exact version: got %s %s at %s, want 0.1.0 first at %s", version, description, path, want)
	}
	if _, description, _ := second.pulled(chartsDir, "0.1.0"); description != "second" {
		t.Errorf("another repository's chart of the same name and version: got the %s one", description)
	}
	if version, _, path := first.pulled(chartsDir, "0.*"); version != "0.2.0" || filepath.Base(path) != "0.2.0" {
		t.Errorf("range: got %s at %s, want 0.2.0", version, path)
	}

	first.add("0.3.0", "first")
	if version, _, _ := first.pulled(chartsDir, "0.*"); version != "0.3.0" {
		t.Errorf("range after a release: got %s, want 0.3.0", version)
	}
	if version, _, _ := first.pulled(chartsDir, ""); version != "0.3.0" {
		t.Errorf("latest: got %s, want 0.3.0", version)
	}

	first.server.Close()
	if version, _, _ := first.pulled(chartsDir, "0.1.0"); version != "0.1.0" {
		t.Errorf("cached exact version without the repository: got %s", version)
	}
}

// TestPullsOfOneChartAtOnceAllSucceed checks that pulls of the same chart
// into the same charts directory can run at the same time. Each pull gets
// the chart, whichever finishes first.
func TestPullsOfOneChartAtOnceAllSucceed(t *testing.T) {
	for _, name := range []string{"HELM_CACHE_HOME", "HELM_CONFIG_HOME", "HELM_DATA_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	repository := newChartRepository(t)
	repository.add("0.1.0", "only")
	chartsDir := t.TempDir()
	var wg sync.WaitGroup
	paths := make([]string, 8)
	errs := make([]error, len(paths))
	for i := range paths {
		wg.Go(func() { paths[i], errs[i] = Pull(chartsDir, repository.server.URL, "web", "0.1.0") })
	}
	wg.Wait()
	for i := range paths {
		if errs[i] != nil || paths[i] != paths[0] {
			t.Errorf("pull %d: %q, %v; want %q", i, paths[i], errs[i], paths[0])
		}
	}
}

// TestChartsPullsEachChartOnce checks that a Charts pulls a chart only
// once, however many callers ask for it, at the same time or later. This
// way every Application that uses a version range gets the same chart.
func TestChartsPullsEachChartOnce(t *testing.T) {
	for _, name := range []string{"HELM_CACHE_HOME", "HELM_CONFIG_HOME", "HELM_DATA_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	repository := newChartRepository(t)
	repository.add("0.1.0", "first")
	charts := NewCharts(t.TempDir())
	var wg sync.WaitGroup
	paths := make([]string, 8)
	for i := range paths {
		wg.Go(func() {
			path, err := charts.Pull(repository.server.URL, "web", "0.*")
			if err != nil {
				t.Error(err)
			}
			paths[i] = path
		})
	}
	wg.Wait()
	repository.add("0.2.0", "second")
	later, err := charts.Pull(repository.server.URL, "web", "0.*")
	if err != nil {
		t.Fatal(err)
	}
	for i, path := range append(paths, later) {
		if path != paths[0] || filepath.Base(path) != "0.1.0" {
			t.Errorf("pull %d got %q, want the one 0.1.0 chart at %q", i, path, paths[0])
		}
	}
	if n := repository.downloads.Load(); n != 1 {
		t.Errorf("downloaded the chart %d times, want once", n)
	}
}

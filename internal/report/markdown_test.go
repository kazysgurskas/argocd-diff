package report

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kazysgurskas/argocd-diff/internal/diff"
)

func file(app, project, cluster, namespace, kind, name string, status diff.Status, add, del int) diff.File {
	path := app + "/"
	if namespace != "" {
		path += namespace + "/"
	}
	path += kind + "/" + name + ".yaml"
	return diff.File{
		Path:   path,
		Status: status,
		Resource: &diff.Resource{
			App: app, Project: project, Cluster: cluster,
			Namespace: namespace, Kind: kind, Name: name,
		},
		Additions: add,
		Deletions: del,
	}
}

func render(t *testing.T, r *diff.Result, opts MarkdownOptions) string {
	t.Helper()
	var b strings.Builder
	if err := WriteMarkdown(&b, r, opts); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestMarkdownNoChanges(t *testing.T) {
	out := render(t, &diff.Result{}, MarkdownOptions{})
	if !strings.HasPrefix(out, "**No rendered changes.**") {
		t.Fatalf("unexpected output:\n%s", out)
	}
	if strings.Contains(out, "|") {
		t.Fatalf("table rendered for an empty result:\n%s", out)
	}
}

func TestMarkdownSummary(t *testing.T) {
	r := &diff.Result{
		Files: []diff.File{
			file("shop", "prod", "euw2", "shop", "Deployment", "web", diff.StatusModified, 3, 1),
			file("shop", "prod", "euw2", "shop", "Secret", "web-env", diff.StatusModified, 1, 1),
			file("shop", "prod", "euw2", "shop", "Service", "web-old", diff.StatusDeleted, 0, 12),
			file("shop", "stage", "euw3", "shop", "HTTPRoute", "web", diff.StatusAdded, 20, 0),
			file("ops", "prod", "euw2", "", "Namespace", "ops", diff.StatusAdded, 5, 0),
			{Path: "stray.yaml", Status: diff.StatusAdded, Additions: 2},
		},
		Added: 3, Modified: 2, Deleted: 1, Additions: 31, Deletions: 14,
	}
	out := render(t, r, MarkdownOptions{})

	for _, want := range []string{
		"**6 manifests changed**: 3 added, 2 modified, 1 deleted (+31 / −14)",
		"| `ops` | `prod` | `euw2` | 1 |  |  | +5 / −0 |",
		"| `shop` | `prod` | `euw2` |  | 2 | 1 | +4 / −14 |",
		"| `shop` | `stage` | `euw3` | 1 |  |  | +20 / −0 |",
		"| `stray.yaml` |  |  | 1 |  |  | +2 / −0 |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "<details>") {
		t.Errorf("table collapsed below the threshold:\n%s", out)
	}
}

func TestMarkdownCollapsesLargeTables(t *testing.T) {
	r := &diff.Result{}
	for i := 0; i < 10; i++ {
		r.Files = append(r.Files, file("app"+string(rune('a'+i)), "prod", "euw2", "ns", "ConfigMap", "cm", diff.StatusModified, 1, 1))
	}
	r.Modified = 10
	out := render(t, r, MarkdownOptions{CollapseAfter: 8})
	if !strings.Contains(out, "<details>\n<summary>10 applications</summary>") {
		t.Errorf("table not collapsed:\n%s", out)
	}
	out = render(t, r, MarkdownOptions{CollapseAfter: -1})
	if strings.Contains(out, "<details>") {
		t.Errorf("table collapsed with CollapseAfter -1:\n%s", out)
	}
}

// TestMarkdownCapsTheTable checks that the table lists at most maxTableRows
// applications and says how many more the report lists, so that a summary
// stays within GitHub's limit for a comment.
func TestMarkdownCapsTheTable(t *testing.T) {
	r := &diff.Result{}
	for i := range maxTableRows + 2 {
		r.Files = append(r.Files, file(fmt.Sprintf("app-%04d", i), "prod", "euw2", "ns", "ConfigMap", "cm", diff.StatusModified, 1, 1))
	}
	r.Modified = len(r.Files)
	out := render(t, r, MarkdownOptions{})
	if got := strings.Count(out, "| `app-"); got != maxTableRows {
		t.Errorf("table rows = %d, want %d", got, maxTableRows)
	}
	if !strings.Contains(out, "| `app-0299` |") || strings.Contains(out, "| `app-0300` |") {
		t.Errorf("the table does not end at the cap:\n%s", out[len(out)-400:])
	}
	if !strings.Contains(out, "\nThe report lists 2 more applications.\n\n</details>") {
		t.Errorf("no count of the applications left out:\n%s", out[len(out)-400:])
	}
	if !strings.Contains(out, "<summary>302 applications</summary>") {
		t.Errorf("the summary line does not count every application:\n%s", out[:300])
	}
}

// TestMarkdownWarnsAboutSkippedSources checks that sources that were not
// rendered are listed in a warning, whether or not anything changed. A
// source skipped on only one side is marked with that side, a reason that
// spans lines is put on one line, and a long list is cut short.
func TestMarkdownWarnsAboutSkippedSources(t *testing.T) {
	skipped := []diff.SkippedSource{
		{App: "web", Source: "https://github.com/example/gitops path apps/web", Reason: "Plugin sources are not rendered", Base: true, Head: true},
		{App: "web", Source: "https://github.com/example/other path charts/web", Reason: "its repository is not the checkout's", Head: true},
		{App: "jobs", Reason: "multiple sources have ref \"values\"\nsecond line", Base: true},
	}
	for _, tt := range []struct {
		name   string
		result *diff.Result
	}{
		{name: "no changes", result: &diff.Result{Skipped: skipped}},
		{name: "changes", result: &diff.Result{
			Files:   []diff.File{file("web", "prod", "euw2", "web", "Deployment", "web", diff.StatusModified, 1, 1)},
			Skipped: skipped, Modified: 1, Additions: 1, Deletions: 1,
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out := render(t, tt.result, MarkdownOptions{})
			for _, want := range []string{
				"\n> [!WARNING]\n> **3 sources not rendered**, so their changes don't show here:\n",
				"> - `web` `https://github.com/example/gitops path apps/web`: Plugin sources are not rendered\n",
				"> - `web` `https://github.com/example/other path charts/web`: its repository is not the checkout's (head only)\n",
				"> - `jobs`: multiple sources have ref \"values\" second line (base only)\n",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in:\n%s", want, out)
				}
			}
		})
	}

	var many []diff.SkippedSource
	for i := range maxWarningsListed + 3 {
		many = append(many, diff.SkippedSource{App: fmt.Sprintf("app-%02d", i), Reason: "Plugin sources are not rendered", Base: true, Head: true})
	}
	out := render(t, &diff.Result{Skipped: many}, MarkdownOptions{})
	if got := strings.Count(out, "\n> - `app-"); got != maxWarningsListed {
		t.Errorf("listed %d sources, want %d:\n%s", got, maxWarningsListed, out)
	}
	if !strings.Contains(out, "> - and 3 more, listed in the report\n") {
		t.Errorf("no pointer to the rest:\n%s", out)
	}

	out = render(t, &diff.Result{Skipped: many[:1]}, MarkdownOptions{})
	if !strings.Contains(out, "**1 source not rendered**, so its changes don't show here:") {
		t.Errorf("singular wording:\n%s", out)
	}
	if out := render(t, &diff.Result{}, MarkdownOptions{}); strings.Contains(out, "[!WARNING]") {
		t.Errorf("a warning without skipped sources:\n%s", out)
	}
}

// TestMarkdownWarnsAboutRepeatedResources checks that objects rendered more
// than once are listed in the warning, either alone or after the sources
// that were not rendered.
func TestMarkdownWarnsAboutRepeatedResources(t *testing.T) {
	repeated := []diff.RepeatedResource{{App: "web", Path: "shop/ConfigMap/config.yaml", Count: 2, Head: true}}
	const list = "> **1 resource rendered more than once**; like ArgoCD, only the last copy of each is kept:\n" +
		"> - `web` `shop/ConfigMap/config.yaml`: 2 times (head only)\n"

	out := render(t, &diff.Result{Repeated: repeated}, MarkdownOptions{})
	if !strings.HasSuffix(out, "\n> [!WARNING]\n"+list) {
		t.Errorf("want the repeated resources alone in the warning:\n%s", out)
	}
	skipped := []diff.SkippedSource{{App: "web", Reason: "multiple sources have ref", Base: true, Head: true}}
	out = render(t, &diff.Result{Repeated: repeated, Skipped: skipped}, MarkdownOptions{})
	if !strings.HasSuffix(out, "> - `web`: multiple sources have ref\n>\n"+list) {
		t.Errorf("want the repeated resources after the skipped sources:\n%s", out)
	}
}

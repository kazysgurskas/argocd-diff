package report

import (
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/kazysgurskas/argocd-diff/internal/diff"
)

// BenchmarkRender times the HTML report for a result with a given number of
// modified manifests.
func BenchmarkRender(b *testing.B) {
	for _, count := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("files=%d", count), func(b *testing.B) {
			result := modifiedResult(count)
			meta := Meta{Title: "bench", GeneratedAt: time.Now()}
			b.ReportAllocs()
			for b.Loop() {
				if err := Render(io.Discard, result, meta); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// modifiedResult returns a result with count modified Deployments, spread
// over Applications of ten manifests each. Each file is 30 lines long,
// includes its full text, and has one changed line, an image tag, with
// three lines of context.
func modifiedResult(count int) *diff.Result {
	result := &diff.Result{Modified: count, Additions: count, Deletions: count}
	for i := range count {
		app := fmt.Sprintf("app-%d", i/10)
		name := fmt.Sprintf("web-%d", i)
		baseText, headText := make([]string, 30), make([]string, 30)
		for line := range baseText {
			baseText[line] = fmt.Sprintf("  key-%d: value-%d", line, line)
			headText[line] = baseText[line]
		}
		baseText[15] = "          image: example/web:1.0.0"
		headText[15] = "          image: example/web:1.1.0"
		hunk := diff.Hunk{BaseStart: 13, BaseLines: 7, HeadStart: 13, HeadLines: 7}
		for line := 12; line < 19; line++ {
			switch line {
			case 15:
				hunk.Lines = append(hunk.Lines,
					diff.Line{Type: diff.LineDeleted, Base: line + 1, Text: baseText[line], Highlight: []int{30, 35}},
					diff.Line{Type: diff.LineAdded, Head: line + 1, Text: headText[line], Highlight: []int{30, 35}})
			default:
				hunk.Lines = append(hunk.Lines, diff.Line{Type: diff.LineContext, Base: line + 1, Head: line + 1, Text: baseText[line]})
			}
		}
		result.Files = append(result.Files, diff.File{
			Path:      app + "/" + app + "/Deployment/" + name + ".yaml",
			Status:    diff.StatusModified,
			Resource:  &diff.Resource{App: app, Project: "default", Cluster: "cluster-1", Namespace: app, Kind: "Deployment", Name: name},
			Additions: 1,
			Deletions: 1,
			Hunks:     []diff.Hunk{hunk},
			BaseText:  baseText,
			HeadText:  headText,
		})
	}
	return result
}

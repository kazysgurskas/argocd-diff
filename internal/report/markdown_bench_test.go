package report

import (
	"fmt"
	"io"
	"testing"
)

// BenchmarkWriteMarkdown times the Markdown summary for a result with a
// given number of modified manifests.
func BenchmarkWriteMarkdown(b *testing.B) {
	for _, count := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("files=%d", count), func(b *testing.B) {
			result := modifiedResult(count)
			b.ReportAllocs()
			for b.Loop() {
				if err := WriteMarkdown(io.Discard, result, MarkdownOptions{}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

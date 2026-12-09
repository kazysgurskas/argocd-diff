// Package diff compares two trees of rendered Kubernetes manifests in the
// layout that argocd-diff hydrate writes. It describes every changed file as
// a list of hunks with per-line metadata, ready for a report.
package diff

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pmezard/go-difflib/difflib"
)

// Status is what happened to a file between base and head.
type Status string

// The statuses a File can have.
const (
	StatusAdded    Status = "added"
	StatusDeleted  Status = "deleted"
	StatusModified Status = "modified"
)

// LineType is the role of a line within a hunk.
type LineType string

// The roles a Line can have.
const (
	LineContext LineType = "ctx"
	LineAdded   LineType = "add"
	LineDeleted LineType = "del"
)

// Line is one line of a hunk. Base and Head are 1-based line numbers in the
// respective file, or 0 when the line does not exist there. Highlight is the
// [start, end) range of Text that differs from the paired line on the other
// side. It is set on a modified line that shares its beginning or its end
// with the paired line. The range is counted in Unicode code points, not
// bytes, so that a viewer in any language can slice the text by character.
type Line struct {
	Type      LineType `json:"t"`
	Base      int      `json:"b,omitempty"`
	Head      int      `json:"h,omitempty"`
	Text      string   `json:"x"`
	Highlight []int    `json:"hl,omitempty"`
}

// Hunk is a run of changed lines with surrounding context, as in a unified
// diff. The starts are 1-based line numbers; the counts are lines covered on
// each side.
type Hunk struct {
	BaseStart int    `json:"bs"`
	BaseLines int    `json:"bl"`
	HeadStart int    `json:"hs"`
	HeadLines int    `json:"hl"`
	Lines     []Line `json:"lines"`
}

// File is one changed manifest.
type File struct {
	// Path is the file's path relative to the tree root, with forward
	// slashes, the same in base and head.
	Path      string    `json:"path"`
	Status    Status    `json:"status"`
	Resource  *Resource `json:"resource,omitempty"`
	Additions int       `json:"additions"`
	Deletions int       `json:"deletions"`
	Hunks     []Hunk    `json:"hunks"`
	// BaseText and HeadText hold the whole file when the file is modified
	// and small enough (see Options.FullTextLimit), so that a viewer can
	// expand the context between hunks. They are nil otherwise.
	BaseText []string `json:"base,omitempty"`
	HeadText []string `json:"head,omitempty"`
}

// SkippedSource is a source of an Application that was not rendered on
// one side or both, so the comparison cannot show what changed in it.
type SkippedSource struct {
	// App is the name of the Application the source belongs to.
	App string `json:"app"`
	// Source identifies the source. It is empty when the whole Application
	// was not rendered.
	Source string `json:"source,omitempty"`
	// Reason says why the source was not rendered.
	Reason string `json:"reason"`
	// Base and Head say on which side the source was not rendered.
	Base bool `json:"base,omitempty"`
	Head bool `json:"head,omitempty"`
}

// RepeatedResource is an object that an Application renders more than once
// on one side or both. Like ArgoCD, the render keeps the last copy, so the
// comparison cannot show a change to the others.
type RepeatedResource struct {
	// App is the name of the Application that renders the object.
	App string `json:"app"`
	// Path is the file that the kept copy is written to, relative to the
	// Application's directory.
	Path string `json:"path"`
	// Count is how many times the Application renders the object.
	Count int `json:"count"`
	// Base and Head say on which side the object was repeated.
	Base bool `json:"base,omitempty"`
	Head bool `json:"head,omitempty"`
}

// Result is the comparison of two trees.
type Result struct {
	Files     []File `json:"files"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Added     int    `json:"added"`
	Deleted   int    `json:"deleted"`
	Modified  int    `json:"modified"`
	// Skipped is Options.Skipped, carried to the report.
	Skipped []SkippedSource `json:"skipped,omitempty"`
	// Repeated is Options.Repeated, carried to the report.
	Repeated []RepeatedResource `json:"repeated,omitempty"`
}

// Options tune a comparison. The zero value asks for no context and no full
// text; DefaultOptions is the usual starting point.
type Options struct {
	// Context is the number of unchanged lines kept around each change.
	// Negative means DefaultContext.
	Context int
	// FullTextLimit is the largest size, in lines, of a modified file whose
	// full text is kept. Zero means never; negative means
	// DefaultFullTextLimit.
	FullTextLimit int
	// Applications supplies the project and destination cluster of each
	// Application, by name, for the resources rendered under its directory.
	// Nil leaves those fields empty.
	Applications Applications
	// Skipped lists the sources that were not rendered into the trees, for
	// the report to warn about.
	Skipped []SkippedSource
	// Repeated lists the objects rendered more than once, for the report
	// to warn about.
	Repeated []RepeatedResource
}

// Defaults for Options, used by the command line.
const (
	DefaultContext       = 3
	DefaultFullTextLimit = 2000
)

// DefaultOptions returns the options the command line uses by default.
func DefaultOptions() Options {
	return Options{Context: DefaultContext, FullTextLimit: DefaultFullTextLimit}
}

// Compare diffs the manifest trees at baseDir and headDir. Only .yaml and
// .yml files are compared; everything else is ignored. Files are listed in
// path order.
//
// Both trees are read into memory whole, and modified files of up to
// Options.FullTextLimit lines keep their full text in the result. Manifest
// trees are small enough for that. If one is not, lower the limit.
func Compare(baseDir, headDir string, opts Options) (*Result, error) {
	context := opts.Context
	if context < 0 {
		context = DefaultContext
	}
	fullTextLimit := opts.FullTextLimit
	if fullTextLimit < 0 {
		fullTextLimit = DefaultFullTextLimit
	}

	base, err := readTree(baseDir)
	if err != nil {
		return nil, fmt.Errorf("read base tree: %w", err)
	}
	head, err := readTree(headDir)
	if err != nil {
		return nil, fmt.Errorf("read head tree: %w", err)
	}

	paths := make(map[string]struct{}, len(base)+len(head))
	for p := range base {
		paths[p] = struct{}{}
	}
	for p := range head {
		paths[p] = struct{}{}
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)

	result := &Result{Skipped: opts.Skipped, Repeated: opts.Repeated}
	for _, p := range sorted {
		b, inBase := base[p]
		h, inHead := head[p]
		if inBase && inHead && b == h {
			continue
		}
		f := File{Path: p}
		switch {
		case !inBase:
			f.Status = StatusAdded
			f.Hunks = []Hunk{wholeFileHunk(splitLines(h), LineAdded)}
			f.Resource = resourceFor(p, h, opts.Applications)
			result.Added++
		case !inHead:
			f.Status = StatusDeleted
			f.Hunks = []Hunk{wholeFileHunk(splitLines(b), LineDeleted)}
			f.Resource = resourceFor(p, b, opts.Applications)
			result.Deleted++
		default:
			f.Status = StatusModified
			bl, hl := splitLines(b), splitLines(h)
			f.Hunks = hunks(bl, hl, context)
			f.Resource = resourceFor(p, h, opts.Applications)
			if fullTextLimit > 0 && len(bl) <= fullTextLimit && len(hl) <= fullTextLimit {
				f.BaseText, f.HeadText = bl, hl
			}
			result.Modified++
		}
		for _, hk := range f.Hunks {
			for _, l := range hk.Lines {
				switch l.Type {
				case LineAdded:
					f.Additions++
				case LineDeleted:
					f.Deletions++
				}
			}
		}
		result.Additions += f.Additions
		result.Deletions += f.Deletions
		result.Files = append(result.Files, f)
	}
	return result, nil
}

// readTree returns every manifest under root, keyed by slash-separated
// relative path.
func readTree(root string) (map[string]string, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", root)
	}
	files := make(map[string]string)
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !isManifest(d.Name()) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = string(content)
		return nil
	})
	return files, err
}

func isManifest(name string) bool {
	return strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")
}

// splitLines splits text into lines without a trailing empty element for the
// final newline.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// wholeFileHunk is the single hunk of an added or deleted file.
func wholeFileHunk(lines []string, t LineType) Hunk {
	h := Hunk{Lines: make([]Line, 0, len(lines))}
	for i, text := range lines {
		l := Line{Type: t, Text: text}
		if t == LineAdded {
			l.Head = i + 1
		} else {
			l.Base = i + 1
		}
		h.Lines = append(h.Lines, l)
	}
	if t == LineAdded {
		h.HeadStart, h.HeadLines = 1, len(lines)
	} else {
		h.BaseStart, h.BaseLines = 1, len(lines)
	}
	return h
}

// hunks computes the unified-diff hunks between two line slices.
func hunks(base, head []string, context int) []Hunk {
	matcher := difflib.NewMatcher(base, head)
	var out []Hunk
	for _, group := range matcher.GetGroupedOpCodes(context) {
		if len(group) == 0 {
			continue
		}
		first, last := group[0], group[len(group)-1]
		h := Hunk{
			BaseStart: first.I1 + 1,
			BaseLines: last.I2 - first.I1,
			HeadStart: first.J1 + 1,
			HeadLines: last.J2 - first.J1,
		}
		for _, op := range group {
			switch op.Tag {
			case 'e':
				for k := 0; k < op.I2-op.I1; k++ {
					h.Lines = append(h.Lines, Line{Type: LineContext, Base: op.I1 + k + 1, Head: op.J1 + k + 1, Text: base[op.I1+k]})
				}
			case 'd':
				h.Lines = append(h.Lines, deletedLines(base, op.I1, op.I2)...)
			case 'i':
				h.Lines = append(h.Lines, addedLines(head, op.J1, op.J2)...)
			case 'r':
				del := deletedLines(base, op.I1, op.I2)
				add := addedLines(head, op.J1, op.J2)
				highlightPairs(del, add)
				h.Lines = append(h.Lines, del...)
				h.Lines = append(h.Lines, add...)
			}
		}
		out = append(out, h)
	}
	return out
}

func deletedLines(base []string, from, to int) []Line {
	lines := make([]Line, 0, to-from)
	for i := from; i < to; i++ {
		lines = append(lines, Line{Type: LineDeleted, Base: i + 1, Text: base[i]})
	}
	return lines
}

func addedLines(head []string, from, to int) []Line {
	lines := make([]Line, 0, to-from)
	for j := from; j < to; j++ {
		lines = append(lines, Line{Type: LineAdded, Head: j + 1, Text: head[j]})
	}
	return lines
}

// highlightPairs pairs each deleted line with the added line at the same
// position in the replacement and marks the span that changed on both. The
// span is what is left once the common prefix and suffix are removed.
// Offsets are in code points. Lines with nothing in common, and identical
// lines, get no highlight.
func highlightPairs(del, add []Line) {
	n := len(del)
	if len(add) < n {
		n = len(add)
	}
	for i := 0; i < n; i++ {
		a, b := []rune(del[i].Text), []rune(add[i].Text)
		prefix := commonPrefix(a, b)
		suffix := commonSuffix(a[prefix:], b[prefix:])
		if prefix == 0 && suffix == 0 {
			continue
		}
		if prefix+suffix >= len(a) && prefix+suffix >= len(b) {
			continue
		}
		del[i].Highlight = []int{prefix, len(a) - suffix}
		add[i].Highlight = []int{prefix, len(b) - suffix}
	}
}

func commonPrefix(a, b []rune) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

func commonSuffix(a, b []rune) int {
	n := 0
	for n < len(a) && n < len(b) && a[len(a)-1-n] == b[len(b)-1-n] {
		n++
	}
	return n
}

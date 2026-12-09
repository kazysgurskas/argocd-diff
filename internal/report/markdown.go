package report

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/kazysgurskas/argocd-diff/internal/diff"
)

// MarkdownOptions tune the Markdown summary.
type MarkdownOptions struct {
	// CollapseAfter is the number of application rows above which the table
	// is wrapped in a collapsed <details> block. Zero means DefaultCollapseAfter;
	// negative means never collapse.
	CollapseAfter int
}

// DefaultCollapseAfter is the CollapseAfter used when MarkdownOptions leaves
// it zero.
const DefaultCollapseAfter = 8

// maxTableRows is the largest number of applications that the summary's
// table lists. It keeps the summary of a change to very many applications
// within the 65,536 characters that GitHub allows in a comment.
const maxTableRows = 300

// maxWarningsListed is the largest number of entries that each list in the
// warning block shows. For the rest, the list refers to the report.
const maxWarningsListed = 20

// WriteMarkdown writes a GitHub-flavored Markdown summary of result to w,
// for a pull request comment. The summary has a totals line and a table
// with one row per application, project and cluster. If there are sources
// that were not rendered or objects rendered more than once, a warning that
// lists them follows.
func WriteMarkdown(w io.Writer, result *diff.Result, opts MarkdownOptions) error {
	if result == nil {
		result = &diff.Result{}
	}
	collapseAfter := opts.CollapseAfter
	if collapseAfter == 0 {
		collapseAfter = DefaultCollapseAfter
	}

	var b strings.Builder
	if len(result.Files) == 0 {
		b.WriteString("**No rendered changes.** The manifests of the affected applications are identical before and after this pull request.\n")
		writeWarnings(&b, result)
		_, err := io.WriteString(w, b.String())
		return err
	}

	fmt.Fprintf(&b, "**%s changed**: %s (+%d / −%d)\n",
		plural(len(result.Files), "manifest"),
		strings.Join(nonZero(
			count(result.Added, "added"),
			count(result.Modified, "modified"),
			count(result.Deleted, "deleted"),
		), ", "),
		result.Additions, result.Deletions)

	rows := appRows(result)
	collapse := collapseAfter > 0 && len(rows) > collapseAfter
	b.WriteString("\n")
	if collapse {
		fmt.Fprintf(&b, "<details>\n<summary>%s</summary>\n\n", plural(len(rows), "application"))
	}
	b.WriteString("| Application | Project | Cluster | Added | Modified | Deleted | Lines |\n")
	b.WriteString("|---|---|---|---:|---:|---:|---:|\n")
	for _, r := range rows[:min(len(rows), maxTableRows)] {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | +%d / −%d |\n",
			cell(r.app), cell(r.project), cell(r.cluster),
			blankZero(r.added), blankZero(r.modified), blankZero(r.deleted),
			r.additions, r.deletions)
	}
	if hidden := len(rows) - maxTableRows; hidden > 0 {
		fmt.Fprintf(&b, "\nThe report lists %s.\n", plural(hidden, "more application"))
	}
	if collapse {
		b.WriteString("\n</details>\n")
	}
	writeWarnings(&b, result)

	_, err := io.WriteString(w, b.String())
	return err
}

// writeWarnings writes a GitHub warning block that lists the sources that
// were not rendered and the objects rendered more than once. Without it, a
// reader could mistake what the summary doesn't show for no change. It
// writes nothing when there are none of either.
func writeWarnings(b *strings.Builder, result *diff.Result) {
	if len(result.Skipped) == 0 && len(result.Repeated) == 0 {
		return
	}
	b.WriteString("\n> [!WARNING]\n")
	if skipped := result.Skipped; len(skipped) > 0 {
		theirs := "their changes don't"
		if len(skipped) == 1 {
			theirs = "its changes don't"
		}
		fmt.Fprintf(b, "> **%s not rendered**, so %s show here:\n", plural(len(skipped), "source"), theirs)
		lines := make([]string, len(skipped))
		for i, s := range skipped {
			lines[i] = "`" + s.App + "`"
			if s.Source != "" {
				lines[i] += " `" + s.Source + "`"
			}
			// A reason can span lines, which would end the quote.
			lines[i] += ": " + strings.Join(strings.Fields(s.Reason), " ") + sideNote(s.Base, s.Head)
		}
		writeWarningList(b, lines)
	}
	if repeated := result.Repeated; len(repeated) > 0 {
		if len(result.Skipped) > 0 {
			b.WriteString(">\n")
		}
		fmt.Fprintf(b, "> **%s rendered more than once**; like ArgoCD, only the last copy of each is kept:\n", plural(len(repeated), "resource"))
		lines := make([]string, len(repeated))
		for i, r := range repeated {
			lines[i] = fmt.Sprintf("`%s` `%s`: %d times%s", r.App, r.Path, r.Count, sideNote(r.Base, r.Head))
		}
		writeWarningList(b, lines)
	}
}

// writeWarningList writes lines as a list inside a warning block. It writes
// the first maxWarningsListed lines, then one line that refers to the report
// for the rest.
func writeWarningList(b *strings.Builder, lines []string) {
	for i, line := range lines {
		if i == maxWarningsListed {
			fmt.Fprintf(b, "> - and %d more, listed in the report\n", len(lines)-i)
			return
		}
		fmt.Fprintf(b, "> - %s\n", line)
	}
}

// sideNote marks something found on only one side of the diff.
func sideNote(base, head bool) string {
	switch {
	case base && !head:
		return " (base only)"
	case head && !base:
		return " (head only)"
	}
	return ""
}

type appRow struct {
	app, project, cluster    string
	added, modified, deleted int
	additions, deletions     int
}

// appRows aggregates files per application, project and cluster, in
// that order. Files whose path does not follow the hydrate layout fall under
// their first path segment.
func appRows(result *diff.Result) []appRow {
	type key struct{ app, project, cluster string }
	byKey := map[key]*appRow{}
	for _, f := range result.Files {
		k := key{}
		if f.Resource != nil {
			k = key{f.Resource.App, f.Resource.Project, f.Resource.Cluster}
		}
		if k.app == "" {
			k.app, _, _ = strings.Cut(f.Path, "/")
		}
		r := byKey[k]
		if r == nil {
			r = &appRow{app: k.app, project: k.project, cluster: k.cluster}
			byKey[k] = r
		}
		switch f.Status {
		case diff.StatusAdded:
			r.added++
		case diff.StatusModified:
			r.modified++
		case diff.StatusDeleted:
			r.deleted++
		}
		r.additions += f.Additions
		r.deletions += f.Deletions
	}
	rows := make([]appRow, 0, len(byKey))
	for _, r := range byKey {
		rows = append(rows, *r)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.app != b.app {
			return a.app < b.app
		}
		if a.project != b.project {
			return a.project < b.project
		}
		return a.cluster < b.cluster
	})
	return rows
}

func count(n int, what string) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d %s", n, what)
}

func nonZero(parts ...string) []string {
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func blankZero(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// cell escapes a value for a Markdown table cell.
func cell(s string) string {
	if s == "" {
		return ""
	}
	return "`" + strings.ReplaceAll(s, "|", "\\|") + "`"
}

package cmd

import (
	"cmp"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"

	"github.com/kazysgurskas/argocd-diff/internal/diff"
	"github.com/kazysgurskas/argocd-diff/internal/hydrate"
	"github.com/kazysgurskas/argocd-diff/internal/report"
	"github.com/kazysgurskas/argocd-diff/internal/version"
)

type diffOptions struct {
	base, head   string
	applications string
	// noHydrate means base and head are rendered trees, not checkouts.
	noHydrate bool
	renderFlags
	renderedDir string
	report      string
	summary     string
	// baseApplications and headApplications are the deprecated way to set
	// the Application files of rendered trees.
	baseApplications string
	headApplications string
	context          int
	fullTextLimit    int
	meta             report.Meta
}

// addDiffFlags binds the root command's flags in the order help shows them:
// inputs, hydration, outputs, then the report header.
func addDiffFlags(cmd *cobra.Command, o *diffOptions) {
	f := cmd.Flags()
	f.SortFlags = false
	f.StringVar(&o.base, "base", "base", "Base checkout of the GitOps repository: a directory or a .zip of one")
	f.StringVar(&o.head, "head", "head", "Head checkout of the GitOps repository: a directory or a .zip of one")
	f.StringVar(&o.applications, "applications", "applications.yaml",
		"ArgoCD Application file inside each checkout, as \"helm template\" of an app-of-apps chart writes it")
	f.BoolVar(&o.noHydrate, "no-hydrate", false,
		"Base and head are already rendered manifest trees, as \"argocd-diff hydrate\" writes them; diff them as they are")
	addRenderFlags(cmd, &o.renderFlags)
	f.StringVar(&o.renderedDir, "rendered-dir", "",
		"Keep the rendered manifests of both sides here, as base/ and head/, for other tools to scan (default: a temporary directory)")
	f.StringVar(&o.report, "report", "diff.html", "HTML report to write")
	f.StringVar(&o.summary, "summary", "", "Markdown summary to write, for a pull request comment (default: none)")
	f.IntVar(&o.context, "context", diff.DefaultContext, "Unchanged lines the report keeps around each change")
	f.IntVar(&o.fullTextLimit, "full-text-limit", diff.DefaultFullTextLimit,
		"Largest modified file, in lines, whose whole text the report embeds so context can be expanded (-1: never)")
	f.StringVar(&o.meta.Title, "title", "", "Title of the report (default: \"<repo> #<pr-number>\", or the two paths)")
	f.StringVar(&o.meta.Repo, "repo", envOr("GITHUB_REPOSITORY", ""),
		"Repository as owner/name, shown in the report header (default: $GITHUB_REPOSITORY)")
	f.IntVar(&o.meta.PRNumber, "pr-number", prNumberFromEnv(),
		"Pull request number, shown in the report header (default: from $GITHUB_REF or $GITHUB_PR_NUMBER)")
	f.StringVar(&o.meta.PRTitle, "pr-title", "", "Pull request title, shown in the report header")
	f.StringVar(&o.meta.PRURL, "pr-url", "", "Link from the report header to the pull request (default: github.com/<repo>/pull/<pr-number>)")
	f.StringVar(&o.meta.BaseRef, "base-ref", envOr("GITHUB_BASE_REF", ""), "Base branch, shown in the report header (default: $GITHUB_BASE_REF)")
	f.StringVar(&o.meta.HeadRef, "head-ref", envOr("GITHUB_HEAD_REF", ""), "Head branch, shown in the report header (default: $GITHUB_HEAD_REF)")
	f.StringVar(&o.meta.Author, "author", "", "Pull request author, shown in the report header")

	// The 1.0 names. A deprecated flag still works, warns, and is hidden
	// from help.
	f.StringVar(&o.report, "output", "diff.html", "")
	_ = f.MarkDeprecated("output", "use --report")
	f.StringVar(&o.renderedDir, "rendered", "", "")
	_ = f.MarkDeprecated("rendered", "use --rendered-dir")
	f.StringVar(&o.baseApplications, "base-applications", "", "")
	_ = f.MarkDeprecated("base-applications", "put applications.yaml at the root of the base tree")
	f.StringVar(&o.headApplications, "head-applications", "", "")
	_ = f.MarkDeprecated("head-applications", "put applications.yaml at the root of the head tree")
}

func runDiff(cmd *cobra.Command, o *diffOptions) error {
	baseDir, cleanupBase, err := diff.OpenTree(o.base)
	if err != nil {
		return fmt.Errorf("base: %w", err)
	}
	defer cleanupBase()
	headDir, cleanupHead, err := diff.OpenTree(o.head)
	if err != nil {
		return fmt.Errorf("head: %w", err)
	}
	defer cleanupHead()

	var apps diff.Applications
	var skipped []diff.SkippedSource
	var repeated []diff.RepeatedResource
	if o.noHydrate {
		apps, err = applicationsOf(baseDir, o.baseApplications, headDir, o.headApplications)
		if err != nil {
			return err
		}
	} else {
		if o.baseApplications != "" || o.headApplications != "" {
			return errors.New("--base-applications and --head-applications apply only with --no-hydrate; hydrated trees are labelled from the Applications they are rendered from")
		}
		rendered := o.renderedDir
		if rendered == "" {
			if rendered, err = os.MkdirTemp("", "argocd-diff-"); err != nil {
				return err
			}
			defer func() { _ = os.RemoveAll(rendered) }()
		}
		opts, err := o.options()
		if err != nil {
			return err
		}
		// Both sides use one key, so that a Secret value shows as changed
		// only when it changed. Every run gets a new key, so that values
		// can't be compared across runs.
		opts.RedactionKey = []byte(rand.Text())
		// The two sides render at the same time and share opts.Charts, so a
		// chart that both use is pulled once.
		var baseApps, headApps diff.Applications
		var baseWarnings, headWarnings renderWarnings
		var sides errgroup.Group
		sides.Go(func() error {
			var err error
			if baseDir, baseApps, baseWarnings, err = hydrateSide(baseDir, filepath.Join(rendered, "base"), o.applications, opts); err != nil {
				return fmt.Errorf("base: %w", err)
			}
			return nil
		})
		sides.Go(func() error {
			var err error
			if headDir, headApps, headWarnings, err = hydrateSide(headDir, filepath.Join(rendered, "head"), o.applications, opts); err != nil {
				return fmt.Errorf("head: %w", err)
			}
			return nil
		})
		if err := sides.Wait(); err != nil {
			return err
		}
		apps = baseApps.Merge(headApps)
		skipped = skippedSources(baseWarnings.skipped, headWarnings.skipped)
		repeated = repeatedResources(baseWarnings.repeated, headWarnings.repeated)
	}
	result, err := diff.Compare(baseDir, headDir, diff.Options{
		Context: o.context, FullTextLimit: o.fullTextLimit,
		Applications: apps, Skipped: skipped, Repeated: repeated,
	})
	if err != nil {
		return err
	}

	o.meta.GeneratedAt = time.Now().UTC()
	o.meta.Tool = "argocd-diff " + version.Version
	if o.meta.Title == "" {
		switch {
		case o.meta.Repo != "" && o.meta.PRNumber > 0:
			o.meta.Title = fmt.Sprintf("%s #%d", o.meta.Repo, o.meta.PRNumber)
		default:
			o.meta.Title = fmt.Sprintf("%s → %s", o.base, o.head)
		}
	}
	if o.meta.PRURL == "" && o.meta.PRNumber > 0 && strings.Count(o.meta.Repo, "/") == 1 {
		o.meta.PRURL = fmt.Sprintf("https://github.com/%s/pull/%d", o.meta.Repo, o.meta.PRNumber)
	}

	out, err := os.Create(o.report)
	if err != nil {
		return fmt.Errorf("create %s: %w", o.report, err)
	}
	defer func() { _ = out.Close() }()
	if err := report.Render(out, result, o.meta); err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	if o.summary != "" {
		if err := writeSummary(o.summary, result); err != nil {
			return err
		}
	}

	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Wrote %s: %d files changed (%d added, %d modified, %d deleted), +%d -%d\n",
		o.report, len(result.Files), result.Added, result.Modified, result.Deleted, result.Additions, result.Deletions)
	return nil
}

func writeSummary(path string, result *diff.Result) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	if err := report.WriteMarkdown(f, result, report.MarkdownOptions{}); err != nil {
		_ = f.Close()
		return fmt.Errorf("write summary: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}

// hydrateSide renders the Applications in the file at applications, which is
// relative to the checkout at root, into out. It first removes whatever an
// earlier run left in out. It returns out with the index of the
// Applications it rendered and its warnings.
func hydrateSide(root, out, applications string, opts hydrate.Options) (string, diff.Applications, renderWarnings, error) {
	file := filepath.Join(root, applications)
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		return "", nil, renderWarnings{}, fmt.Errorf("%s has no %s; if it is a rendered tree rather than a checkout, pass --no-hydrate", root, applications)
	}
	if err := os.RemoveAll(out); err != nil {
		return "", nil, renderWarnings{}, err
	}
	opts.Root = root
	apps, warnings, err := hydrateTree(file, out, opts)
	if err != nil {
		return "", nil, renderWarnings{}, err
	}
	return out, diff.IndexApplications(apps), warnings, nil
}

// sides says on which side of the diff something was found.
type sides struct {
	base, head bool
}

// mergeSides returns each item of base and head once, with the sides it was
// found on.
func mergeSides[T comparable](base, head []T) map[T]sides {
	merged := make(map[T]sides, len(base)+len(head))
	for _, item := range base {
		found := merged[item]
		found.base = true
		merged[item] = found
	}
	for _, item := range head {
		found := merged[item]
		found.head = true
		merged[item] = found
	}
	return merged
}

// skippedSources merges the sources skipped in base and in head into the
// list the report shows, sorted by application, source and reason. A source
// skipped on both sides for the same reason is listed once.
func skippedSources(base, head []hydrate.SkippedSource) []diff.SkippedSource {
	merged := mergeSides(base, head)
	skipped := make([]diff.SkippedSource, 0, len(merged))
	for s, found := range merged {
		skipped = append(skipped, diff.SkippedSource{App: s.Application, Source: s.Source, Reason: s.Reason, Base: found.base, Head: found.head})
	}
	slices.SortFunc(skipped, func(a, b diff.SkippedSource) int {
		return cmp.Or(strings.Compare(a.App, b.App), strings.Compare(a.Source, b.Source), strings.Compare(a.Reason, b.Reason))
	})
	return skipped
}

// repeatedResources merges the objects rendered more than once in base and
// in head into the list the report shows, sorted by application and path.
// An object repeated the same number of times on both sides is listed once.
func repeatedResources(base, head []hydrate.RepeatedResource) []diff.RepeatedResource {
	merged := mergeSides(base, head)
	repeated := make([]diff.RepeatedResource, 0, len(merged))
	for r, found := range merged {
		repeated = append(repeated, diff.RepeatedResource{App: r.Application, Path: r.Path, Count: r.Count, Base: found.base, Head: found.head})
	}
	slices.SortFunc(repeated, func(a, b diff.RepeatedResource) int {
		return cmp.Or(strings.Compare(a.App, b.App), strings.Compare(a.Path, b.Path), cmp.Compare(a.Count, b.Count))
	})
	return repeated
}

// applicationsOf reads the Application resources of both rendered trees: the
// given files, or applications.yaml at each tree root when it exists. Head
// wins where both trees define the same Application.
func applicationsOf(baseDir, basePath, headDir, headPath string) (diff.Applications, error) {
	apps := diff.Applications{}
	for _, tree := range []struct{ dir, path string }{{baseDir, basePath}, {headDir, headPath}} {
		path := tree.path
		if path == "" {
			path = filepath.Join(tree.dir, "applications.yaml")
		}
		loaded, err := diff.LoadApplications(path)
		if err != nil {
			if tree.path == "" && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("applications: %w", err)
		}
		apps = apps.Merge(loaded)
	}
	return apps, nil
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// prNumberFromEnv is the pull request number from the GitHub Actions
// environment: GITHUB_PR_NUMBER when a workflow exports it, otherwise the
// number in a GITHUB_REF of the form refs/pull/<n>/merge. It is zero when
// neither applies.
func prNumberFromEnv() int {
	if n, err := strconv.Atoi(os.Getenv("GITHUB_PR_NUMBER")); err == nil && n > 0 {
		return n
	}
	return prNumberFromRef(os.Getenv("GITHUB_REF"))
}

func prNumberFromRef(ref string) int {
	rest, ok := strings.CutPrefix(ref, "refs/pull/")
	if !ok {
		return 0
	}
	num, _, ok := strings.Cut(rest, "/")
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

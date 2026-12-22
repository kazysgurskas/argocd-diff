package hydrate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/gobwas/glob"
	k8syaml "sigs.k8s.io/yaml"

	"github.com/kazysgurskas/argocd-diff/internal/application"
)

// skipRenderingMarker is a marker in a file that stops ArgoCD from reading
// the file as manifests.
const skipRenderingMarker = "+argocd:skip-file-rendering"

// manifestFile matches the names of the files ArgoCD reads from a
// directory source, unless its extension filter is disabled.
var manifestFile = regexp.MustCompile(`^.*\.(yaml|yml|json|jsonnet)$`)

// renderDirectory joins the manifests of the files under source.Path,
// relative to opts.Root, into one stream of separate documents, in path
// order. It selects the files the way ArgoCD does:
//
//   - only .yaml, .yml, .json and .jsonnet files, unless the directory
//     block sets disableExtensionFilter;
//   - files in subdirectories only when the directory block sets recurse;
//   - no file that the exclude pattern matches, and only files that the
//     include pattern matches. Both patterns are matched against the path
//     below source.Path, where * also matches a slash and {a,b} means a or
//     b;
//   - no file that contains the +argocd:skip-file-rendering marker.
//
// A symbolic link is followed when its target is a file inside opts.Root. A
// link to a target outside opts.Root fails the render. A link whose target
// is missing or is not a file is skipped with a warning. A JSON file must
// hold one object. A YAML file that does not parse is skipped, unless it
// looks like a manifest, in which case it fails the render. Jsonnet files
// are not evaluated. They are skipped, and the skipped result is the
// reason, which lists them.
func renderDirectory(source *application.Source, opts Options) (stream, skipped string, err error) {
	root := filepath.Join(opts.Root, source.Path)
	info, err := os.Stat(root)
	if err != nil {
		return "", "", err
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("%s is not a directory", root)
	}
	settings := application.DirectorySource{}
	if source.Directory != nil {
		settings = *source.Directory
	}
	repoRoot, err := realPath(opts.Root)
	if err != nil {
		return "", "", err
	}

	var documents, jsonnet []string
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && !settings.Recurse {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !settings.DisableExtensionFilter && !manifestFile.MatchString(entry.Name()) {
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			target, err := realPath(path)
			if errors.Is(err, fs.ErrNotExist) {
				slog.Warn("skipping symbolic link whose target is missing", "path", path)
				return nil
			}
			if err != nil {
				return err
			}
			if !isWithin(target, repoRoot) {
				return fmt.Errorf("symbolic link %s points outside the repository, to %s", rel, target)
			}
			if info, err := os.Stat(target); err != nil || !info.Mode().IsRegular() {
				slog.Warn("skipping symbolic link to something other than a file", "path", path)
				return nil
			}
		}
		if settings.Exclude != "" && matchesGlob(settings.Exclude, rel) {
			return nil
		}
		if settings.Include != "" && !matchesGlob(settings.Include, rel) {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(content, []byte(skipRenderingMarker)) {
			return nil
		}
		switch {
		case strings.HasSuffix(entry.Name(), ".jsonnet"):
			jsonnet = append(jsonnet, rel)
			return nil
		case strings.HasSuffix(entry.Name(), ".json"):
			if err := checkJSONObject(content); err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
		default:
			if err := checkYAML(content); err != nil {
				if looksLikeManifest(content) {
					return fmt.Errorf("%s: %w", rel, err)
				}
				slog.Info("skipping a YAML file that is not a manifest", "path", path)
				return nil
			}
		}
		doc := strings.TrimSpace(string(content))
		if !strings.HasPrefix(doc, "---") {
			doc = "---\n" + doc
		}
		documents = append(documents, doc)
		return nil
	})
	if err != nil {
		return "", "", fmt.Errorf("read directory %s: %w", root, err)
	}
	slog.Info("rendering directory", "path", root, "files", len(documents), "recurse", settings.Recurse)
	if len(jsonnet) > 0 {
		slices.Sort(jsonnet)
		skipped = "its Jsonnet files are not rendered: " + strings.Join(jsonnet, ", ")
	}
	return strings.Join(documents, "\n"), skipped, nil
}

// realPath is the absolute path of path with every symbolic link resolved.
func realPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// isWithin reports whether path is dir or below it. Both are clean
// absolute paths.
func isWithin(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// matchesGlob reports whether pattern matches path, the way ArgoCD matches
// the include and exclude patterns of a directory source. A pattern that
// does not compile matches nothing, as in ArgoCD.
func matchesGlob(pattern, path string) bool {
	compiled, err := glob.Compile(pattern)
	if err != nil {
		slog.Warn("ignoring a directory pattern that does not compile", "pattern", pattern, "error", err)
		return false
	}
	return compiled.Match(path)
}

// checkJSONObject returns an error unless content holds one JSON object.
// That is all that ArgoCD reads from a .json file.
func checkJSONObject(content []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(content))
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return fmt.Errorf("parse JSON: %w", err)
	}
	if decoder.More() {
		return errors.New("a JSON file may hold only one object")
	}
	return nil
}

// checkYAML returns an error when content does not parse as a stream of YAML
// documents. A key can be repeated in a mapping, as in ArgoCD.
func checkYAML(content []byte) error {
	for _, document := range documentSeparator.Split(string(content), -1) {
		if _, err := k8syaml.YAMLToJSON([]byte(document)); err != nil {
			return fmt.Errorf("parse YAML: %w", err)
		}
	}
	return nil
}

// looksLikeManifest reports whether content looks like a Kubernetes
// manifest. ArgoCD uses the same check to distinguish a broken manifest
// from another kind of YAML file.
func looksLikeManifest(content []byte) bool {
	return bytes.Contains(content, []byte("apiVersion:")) &&
		bytes.Contains(content, []byte("kind:")) &&
		bytes.Contains(content, []byte("metadata:"))
}

package hydrate

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	k8syaml "sigs.k8s.io/yaml"
)

// Manifest is one Kubernetes object rendered from an application.
type Manifest struct {
	APIVersion string
	Kind       string
	Name       string
	Namespace  string
	// Content is the object's YAML document, starting with "---" and ending
	// with a newline.
	Content string

	// generated means the object has only a generateName, so the cluster
	// gives every copy its own name. Name is then derived from the
	// generateName.
	generated bool
	// withGroup and occurrence give different objects different paths.
	// placeManifests sets them.
	withGroup  bool
	occurrence int
}

// Group is the API group of the manifest's apiVersion, empty for the core
// group.
func (m Manifest) Group() string {
	group, _, ok := strings.Cut(m.APIVersion, "/")
	if !ok {
		return ""
	}
	return group
}

// Path is where the manifest is written below its application's directory:
// <namespace>/<Kind>/<name>.yaml, or <Kind>/<name>.yaml for a cluster-scoped
// object. Characters that cannot appear in a file name are replaced with
// "-". When objects of one application would share a path, Render makes
// their paths different. When their API groups differ, the group is added
// after the kind, as in Certificate.cert-manager.io. Otherwise a number is
// added after the name, starting with -2.
func (m Manifest) Path() string {
	kind := fileName(m.Kind)
	if m.withGroup {
		// The dots of the group are kept. The kind before them stops the
		// element from being "." or "..".
		kind += "." + pathSeparators.Replace(m.Group())
	}
	name := fileName(m.Name)
	if m.occurrence > 1 {
		name += "-" + strconv.Itoa(m.occurrence)
	}
	return filepath.Join(fileName(m.Namespace), kind, name+".yaml")
}

// resourceKey identifies an object the way ArgoCD does when it looks for
// objects that an application renders more than once.
type resourceKey struct {
	group, kind, namespace, name string
}

func (m Manifest) resourceKey() resourceKey {
	return resourceKey{group: m.Group(), kind: m.Kind, namespace: m.Namespace, name: m.Name}
}

// placeManifests keeps only the last copy of each object that appears in
// manifests more than once, as ArgoCD does. It returns the kept manifests
// in order, each with a path of its own. It reports every object that it
// found more than once as a RepeatedResource of application. An object
// with only a generateName is never repeated, because each copy gets its
// own name.
func placeManifests(application string, manifests []Manifest) ([]Manifest, []RepeatedResource) {
	counts := map[resourceKey]int{}
	last := map[resourceKey]int{}
	for i, m := range manifests {
		if !m.generated {
			counts[m.resourceKey()]++
			last[m.resourceKey()] = i
		}
	}
	kept := make([]Manifest, 0, len(last))
	for i, m := range manifests {
		if m.generated || last[m.resourceKey()] == i {
			kept = append(kept, m)
		}
	}
	separatePaths(kept)
	var repeated []RepeatedResource
	for _, m := range kept {
		if n := counts[m.resourceKey()]; !m.generated && n > 1 {
			repeated = append(repeated, RepeatedResource{Application: application, Path: filepath.ToSlash(m.Path()), Count: n})
		}
	}
	return kept, repeated
}

// separatePaths gives each manifest a path of its own. The manifests must
// all be different objects. When several share a path and their API groups
// differ, the ones outside the core group get the group in their path.
// When several still share a path, the first keeps it, and each of the
// others gets the lowest number from 2 up that gives it an unused path.
func separatePaths(manifests []Manifest) {
	byPath := map[string][]int{}
	for i, m := range manifests {
		byPath[m.Path()] = append(byPath[m.Path()], i)
	}
	for _, shared := range byPath {
		groups := map[string]bool{}
		for _, i := range shared {
			groups[manifests[i].Group()] = true
		}
		if len(groups) < 2 {
			continue
		}
		for _, i := range shared {
			manifests[i].withGroup = manifests[i].Group() != ""
		}
	}
	taken := map[string]bool{}
	for _, m := range manifests {
		taken[m.Path()] = true
	}
	first := map[string]bool{}
	for i := range manifests {
		path := manifests[i].Path()
		if !first[path] {
			first[path] = true
			continue
		}
		for n := 2; ; n++ {
			manifests[i].occurrence = n
			if candidate := manifests[i].Path(); !taken[candidate] {
				taken[candidate] = true
				break
			}
		}
	}
}

var unsafeFileNameChars = strings.NewReplacer(":", "-", "/", "-", "\\", "-", ".", "-", " ", "-")

func fileName(name string) string {
	return unsafeFileNameChars.Replace(name)
}

var pathSeparators = strings.NewReplacer("/", "-", "\\", "-")

// redactedValue replaces every Secret value when there is no redaction
// key.
const redactedValue = "***REDACTED***"

// redactedValueOf returns the text that replaces the value of one key of a
// Secret. With a redaction key, the text holds the start of an HMAC of the
// Secret's namespace and name, the key and the value. Between two renders
// made with the same redaction key, a changed value then shows as changed
// and an unchanged value does not, while the value itself cannot be read.
// Without a redaction key, the text is redactedValue.
func redactedValueOf(redactionKey []byte, namespace, name, key string, value any) string {
	if len(redactionKey) == 0 {
		return redactedValue
	}
	mac := hmac.New(sha256.New, redactionKey)
	for _, part := range []string{namespace, name, key, fmt.Sprint(value)} {
		mac.Write([]byte(part))
		mac.Write([]byte{0})
	}
	return fmt.Sprintf("***REDACTED:%x***", mac.Sum(nil)[:4])
}

// documentSeparator matches the "---" that starts a YAML document.
var documentSeparator = regexp.MustCompile(`(?m)^---`)

// parseManifests splits a YAML stream into manifests. A list is replaced by
// the objects in it, as in ArgoCD. Objects without a kind, or without a name
// or generateName, are skipped. Secret values are redacted. Every other
// object that is not in a list is kept as written.
func parseManifests(stream string, redactionKey []byte) ([]Manifest, error) {
	var manifests []Manifest
	for _, doc := range documentSeparator.Split(stream, -1) {
		parsed, err := parseDocument(strings.TrimSpace(doc), redactionKey)
		if err != nil {
			return nil, err
		}
		manifests = append(manifests, parsed...)
	}
	return manifests, nil
}

// parseDocument returns the manifests in one YAML document of a stream, as
// parseManifests describes. This is a single manifest unless the document is
// a list, is empty or is skipped.
func parseDocument(doc string, redactionKey []byte) ([]Manifest, error) {
	if doc == "" {
		return nil, nil
	}
	var obj struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
		Metadata   struct {
			Name         string `yaml:"name"`
			GenerateName string `yaml:"generateName"`
			Namespace    string `yaml:"namespace"`
		} `yaml:"metadata"`
		Items yaml.Node `yaml:"items"`
	}
	if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	// ArgoCD treats any object with a list of items as a list, regardless of
	// the object's kind.
	if obj.Items.Kind == yaml.SequenceNode {
		return parseList(doc, redactionKey)
	}
	name, generated := obj.Metadata.Name, false
	if name == "" && obj.Metadata.GenerateName != "" {
		name, generated = obj.Metadata.GenerateName+"generated", true
	}
	if obj.Kind == "" || name == "" {
		return nil, nil
	}
	if obj.Kind == "Secret" {
		var err error
		if doc, err = redactSecret(doc, obj.Metadata.Namespace, name, redactionKey); err != nil {
			return nil, err
		}
	}
	return []Manifest{{
		APIVersion: obj.APIVersion,
		Kind:       obj.Kind,
		Name:       name,
		Namespace:  obj.Metadata.Namespace,
		Content:    "---\n" + doc + "\n",
		generated:  generated,
	}}, nil
}

// parseList returns the manifests of the objects in a list, such as a kind:
// List or a ConfigMapList. Each object is re-marshalled into a document of
// its own, so that it no longer depends on YAML anchors elsewhere in the
// list. A list inside a list is also expanded.
func parseList(doc string, redactionKey []byte) ([]Manifest, error) {
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := k8syaml.Unmarshal([]byte(doc), &list); err != nil {
		return nil, fmt.Errorf("parse list: %w", err)
	}
	var manifests []Manifest
	for i, item := range list.Items {
		object, err := k8syaml.JSONToYAML(item)
		if err != nil {
			return nil, fmt.Errorf("marshal list item %d: %w", i, err)
		}
		parsed, err := parseDocument(strings.TrimSpace(string(object)), redactionKey)
		if err != nil {
			return nil, fmt.Errorf("list item %d: %w", i, err)
		}
		manifests = append(manifests, parsed...)
	}
	return manifests, nil
}

// redactSecret replaces every value under data and stringData of the Secret
// namespace/name with the result of redactedValueOf. It keeps the keys and
// returns the re-marshalled document. If a key is repeated, the last value
// is used, as in ArgoCD.
func redactSecret(doc, namespace, name string, redactionKey []byte) (string, error) {
	var obj map[string]any
	if err := k8syaml.Unmarshal([]byte(doc), &obj); err != nil {
		return "", fmt.Errorf("parse secret: %w", err)
	}
	for _, field := range []string{"data", "stringData"} {
		values, ok := obj[field].(map[string]any)
		if !ok {
			continue
		}
		redacted := make(map[string]any, len(values))
		for key, value := range values {
			redacted[key] = redactedValueOf(redactionKey, namespace, name, key, value)
		}
		obj[field] = redacted
	}
	out, err := yaml.Marshal(obj)
	if err != nil {
		return "", fmt.Errorf("marshal secret: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

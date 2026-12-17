package manifest

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ServiceTypes are the built-in service types a services: entry may name. The
// watcher's table of what each one means (serviceDefaults) is the source of
// truth for the definitions; a test there keeps the two lists equal. The names
// live here too so `qooq manifest validate` catches `type: postgress` without a
// daemon, instead of the deploy finding it after the app image is built.
var ServiceTypes = []string{"custom", "mariadb", "mongo", "mysql", "postgres", "redis"}

// topLevelKeys are the keys a qooq.yaml may have at its top level, read off
// the Manifest struct so a new field cannot be forgotten here.
var topLevelKeys = yamlKeys(reflect.TypeOf(Manifest{}))

// yamlKeys lists the yaml keys a struct type decodes, following
// `yaml:",inline"` fields, sorted. Every key list the strict check uses comes
// from here, so a field added to a struct is a known key without anyone
// remembering to say so.
func yamlKeys(t reflect.Type) []string {
	var keys []string
	for i := range t.NumField() {
		f := t.Field(i)
		name, inline, skip := yamlName(f)
		switch {
		case skip:
		case inline:
			keys = append(keys, yamlKeys(derefType(f.Type))...)
		default:
			keys = append(keys, name)
		}
	}
	sort.Strings(keys)
	return keys
}

// fieldForKey finds the type of the struct field a yaml key decodes into,
// looking through inline fields. ok is false for a key the struct lacks.
func fieldForKey(t reflect.Type, key string) (reflect.Type, bool) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, inline, skip := yamlName(f)
		switch {
		case skip:
		case inline:
			if ft, ok := fieldForKey(derefType(f.Type), key); ok {
				return ft, true
			}
		case name == key:
			return f.Type, true
		}
	}
	return nil, false
}

// yamlName reads a field's yaml key the way yaml.v3 does: the tag's name, or
// the lowercased field name when the tag gives none.
func yamlName(f reflect.StructField) (name string, inline, skip bool) {
	name, opts, _ := strings.Cut(f.Tag.Get("yaml"), ",")
	if name == "-" || !f.IsExported() {
		return "", false, true
	}
	if strings.Contains(opts, "inline") {
		return "", true, false
	}
	if name == "" {
		name = strings.ToLower(f.Name)
	}
	return name, false, false
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

var yamlNodeType = reflect.TypeOf(yaml.Node{})

// checkKeys rejects a key qooq does not know, at any depth.
//
// A misspelled key is the expensive kind of typo: `servcies:` or `run.evn:`
// parses, is ignored, and the app deploys without its database or its
// environment and with no word about why. The known keys are read off the
// structs the manifest decodes into, so they cannot drift from what is
// actually read. The keys of a map field are the user's own names (env
// variable names, input names, service names, template variables) and are
// never checked; the values under services.<name> and inputs.<name> are.
// Keys starting with "x-" are left alone at every level, the convention for a
// block that only holds YAML anchors or notes for other tools.
//
// Every unknown key is reported in one error, top-level ones first, so a file
// with three typos takes one round trip to fix, not three.
func checkKeys(data []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil || doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		// Not yaml we can walk; the typed decode reports that better.
		return nil
	}
	var top, nested []string
	walkKeys(doc.Content[0], reflect.TypeOf(Manifest{}), "", 0, &top, &nested)
	msgs := append(top, nested...)
	if len(msgs) == 0 {
		return nil
	}
	return fmt.Errorf("%s", strings.Join(msgs, "; "))
}

// maxKeyDepth bounds the walk. Real manifests are a few levels deep; the
// bound only matters for alias tricks that would otherwise expand without end.
const maxKeyDepth = 32

func walkKeys(n *yaml.Node, t reflect.Type, path string, depth int, top, nested *[]string) {
	n = resolveAlias(n)
	if n == nil || depth > maxKeyDepth {
		return
	}
	t = derefType(t)
	if t == yamlNodeType {
		// Kept raw on purpose (the legacy keys); their own check handles them.
		return
	}
	switch t.Kind() {
	case reflect.Struct:
		if n.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Tag == "!!merge" {
				// `<<: *base` (or a list of them) merges a mapping in: its keys
				// become this struct's keys and are checked as such.
				walkMerge(v, t, path, depth+1, top, nested)
				continue
			}
			if strings.HasPrefix(k.Value, "x-") {
				continue
			}
			ft, ok := fieldForKey(t, k.Value)
			if !ok {
				recordUnknown(k, t, path, top, nested)
				continue
			}
			walkKeys(v, ft, joinPath(path, k.Value), depth+1, top, nested)
		}
	case reflect.Map:
		if n.Kind != yaml.MappingNode {
			return
		}
		// The keys are the user's names; only the values have a shape.
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Tag == "!!merge" {
				// `<<: *common` merges entries into this map, not an entry
				// named "<<": each merged value is checked like the others.
				walkMerge(n.Content[i+1], t, path, depth+1, top, nested)
				continue
			}
			walkKeys(n.Content[i+1], t.Elem(), joinPath(path, n.Content[i].Value), depth+1, top, nested)
		}
	case reflect.Slice, reflect.Array:
		if n.Kind != yaml.SequenceNode {
			return
		}
		for i, item := range n.Content {
			walkKeys(item, t.Elem(), fmt.Sprintf("%s[%d]", path, i), depth+1, top, nested)
		}
	}
}

func walkMerge(v *yaml.Node, t reflect.Type, path string, depth int, top, nested *[]string) {
	v = resolveAlias(v)
	if v == nil || depth > maxKeyDepth {
		return
	}
	if v.Kind == yaml.SequenceNode {
		for _, item := range v.Content {
			walkMerge(item, t, path, depth+1, top, nested)
		}
		return
	}
	walkKeys(v, t, path, depth, top, nested)
}

func resolveAlias(n *yaml.Node) *yaml.Node {
	for i := 0; n != nil && n.Kind == yaml.AliasNode && i < maxKeyDepth; i++ {
		n = n.Alias
	}
	if n != nil && n.Kind == yaml.AliasNode {
		return nil
	}
	return n
}

func joinPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// recordUnknown phrases one unknown key. The top level keeps the wording it
// has had since strict keys were introduced; deeper keys are named by their
// full dotted path, the way people refer to them (`run.env`).
func recordUnknown(k *yaml.Node, t reflect.Type, path string, top, nested *[]string) {
	if path == "" {
		*top = append(*top, fmt.Sprintf("unknown top-level key %q%s (known keys: %s)", k.Value, didYouMean(k.Value, topLevelKeys), strings.Join(knownForMessage(), ", ")))
		return
	}
	known := yamlKeys(t)
	*nested = append(*nested, fmt.Sprintf("unknown key %q (line %d)%s (known keys under %s: %s)",
		joinPath(path, k.Value), k.Line, didYouMean(k.Value, known), genericPath(path), strings.Join(known, ", ")))
}

// genericPath names where a key sits without the user's own names in it:
// services.db -> services.<name>, run.files[0] -> run.files[].
func genericPath(path string) string {
	parts := strings.Split(path, ".")
	for i, p := range parts {
		if i == 1 && (parts[0] == "services" || parts[0] == "inputs") {
			p = "<name>"
		}
		if j := strings.IndexByte(p, '['); j >= 0 {
			p = p[:j] + "[]"
		}
		parts[i] = p
	}
	return strings.Join(parts, ".")
}

// knownForMessage leaves out the legacy keys that exist only to be rejected.
func knownForMessage() []string {
	var out []string
	for _, k := range topLevelKeys {
		if k != "requires" && k != "resource" {
			out = append(out, k)
		}
	}
	return out
}

// checkServices validates what can be checked about services without a
// daemon: the type name, and that a custom service names its image.
func checkServices(services map[string]Service) error {
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		s := services[name]
		typ := s.Type
		if typ == "" {
			typ = "custom"
		}
		if !contains(ServiceTypes, typ) {
			return fmt.Errorf("services.%s: unknown type %q%s (known: %s)", name, typ, didYouMean(typ, ServiceTypes), strings.Join(ServiceTypes, ", "))
		}
		if typ == "custom" && s.Image == "" {
			return fmt.Errorf("services.%s: a custom service needs an image (or set type to one of: %s)", name, strings.Join(ServiceTypes[1:], ", "))
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// didYouMean suggests the closest known word when it is close enough to be a
// typo, and nothing otherwise: a wrong suggestion is worse than none.
func didYouMean(got string, known []string) string {
	best, bestDist := "", 3
	for _, k := range known {
		if d := editDistance(strings.ToLower(got), k); d < bestDist {
			best, bestDist = k, d
		}
	}
	if best == "" {
		return ""
	}
	return fmt.Sprintf(" — did you mean %q?", best)
}

// editDistance is the Levenshtein distance; the words compared are short.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

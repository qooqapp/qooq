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
var topLevelKeys = func() []string {
	var keys []string
	t := reflect.TypeOf(Manifest{})
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ","); name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	sort.Strings(keys)
	return keys
}()

// checkTopLevelKeys rejects a top-level key qooq does not know.
//
// A misspelled section is the expensive kind of typo: `servcies:` parses, is
// ignored, and the app deploys without its database and with no word about
// why. Nested keys stay tolerated; it is the section names that a typo turns
// into silence. Keys starting with "x-" are left alone, the convention for a
// block that only holds YAML anchors.
func checkTopLevelKeys(data []byte) error {
	var top map[string]yaml.Node
	if err := yaml.Unmarshal(data, &top); err != nil {
		// Not a mapping at all; the typed decode reports that better.
		return nil
	}
	var unknown []string
	for k := range top {
		if strings.HasPrefix(k, "x-") || contains(topLevelKeys, k) {
			continue
		}
		unknown = append(unknown, k)
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)
	k := unknown[0]
	return fmt.Errorf("unknown top-level key %q%s (known keys: %s)", k, didYouMean(k, topLevelKeys), strings.Join(knownForMessage(), ", "))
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

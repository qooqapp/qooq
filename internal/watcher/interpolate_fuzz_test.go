package watcher

import (
	"strings"
	"testing"
)

// FuzzExpand: ${...} expansion runs over values taken from the project's
// qooq.yaml. It must not panic or loop, and a string without "${" must come
// back unchanged. (Unknown variables being refused is pinned by the table
// tests in interpolate_test.go.)
func FuzzExpand(f *testing.F) {
	for _, seed := range []string{"plain", "${host}", "x-${namespace}-y", "${", "}", "$${host}", "${${host}}", "${unknown.thing}", "${secret.A}", "${component.api.endpoint}"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		s := newInterpolationScope(nil)
		s.set("host", "192.0.2.1")
		s.set("namespace", "default")
		got, err := s.expand(raw)
		if !strings.Contains(raw, "${") && err == nil && got != raw {
			t.Fatalf("expand(%q) = %q; a string without ${ must come back as it was", raw, got)
		}
	})
}

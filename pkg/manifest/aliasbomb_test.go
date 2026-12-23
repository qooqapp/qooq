package manifest

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// aliasBomb is "billion laughs": ten levels of nine aliases each, a few
// hundred bytes that expand to 9^10 nodes if anything walks them naively.
// shape is "seq" or "map", so both the decoder and the key checker (which
// descends into map values) get a bomb of the kind they would walk.
func aliasBomb(shape string) string {
	var b strings.Builder
	b.WriteString("version: 1\n")
	if shape == "map" {
		b.WriteString("x-a0: &a0 {k: lol}\n")
	} else {
		b.WriteString("x-a0: &a0 [lol, lol, lol, lol, lol, lol, lol, lol, lol]\n")
	}
	for i := 1; i <= 9; i++ {
		items := make([]string, 9)
		for j := range items {
			if shape == "map" {
				items[j] = fmt.Sprintf("k%d: *a%d", j, i-1)
			} else {
				items[j] = fmt.Sprintf("*a%d", i-1)
			}
		}
		open, closing := "[", "]"
		if shape == "map" {
			open, closing = "{", "}"
		}
		fmt.Fprintf(&b, "x-a%d: &a%d %s%s%s\n", i, i, open, strings.Join(items, ", "), closing)
	}
	return b.String()
}

// The manifest is a stranger's file: a bomb in it must be refused or ignored
// quickly wherever it is placed, never expanded into the watcher's memory.
func TestAliasBombsDoNotExpand(t *testing.T) {
	cases := []struct{ name, doc string }{
		{"unused under an x- key", aliasBomb("seq")},
		{"read by a list field", aliasBomb("seq") + "run:\n  command: *a9\n"},
		{"read by a map field", aliasBomb("map") + "run:\n  env: *a9\n"},
		{"as a services map", aliasBomb("map") + "services: *a9\n"},
	}
	for _, c := range cases {
		start := time.Now()
		_, err := Parse([]byte(c.doc))
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%s: took %s", c.name, d)
		}
		if strings.HasPrefix(c.name, "unused") {
			continue // never decoded, so nothing to refuse
		}
		if err == nil {
			t.Errorf("%s: parsed", c.name)
		}
	}
}

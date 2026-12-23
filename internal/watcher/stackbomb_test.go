package watcher

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// qooq.stack.yaml comes from the user's repo like qooq.yaml does: an alias
// bomb in it is refused quickly, not expanded.
func TestStackManifestAliasBombIsRefused(t *testing.T) {
	var b strings.Builder
	b.WriteString("version: 1\nstack: demo\nx-a0: &a0 {repo: x}\n")
	for i := 1; i <= 9; i++ {
		items := make([]string, 9)
		for j := range items {
			items[j] = fmt.Sprintf("p%d: *a%d", j, i-1)
		}
		fmt.Fprintf(&b, "x-a%d: &a%d {%s}\n", i, i, strings.Join(items, ", "))
	}
	b.WriteString("projects: *a9\n")
	start := time.Now()
	_, err := parseStackManifest([]byte(b.String()))
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %s", d)
	}
	if err == nil {
		t.Error("an alias bomb parsed")
	}
}

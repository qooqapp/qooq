package watcher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// A tenant's tree of many empty files is tiny on the wire and in bytes, but
// every file is an inode on the node: the checkout is refused past a count.
func TestATenantCheckoutIsCappedByFileCount(t *testing.T) {
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	for i := 0; i < 5; i++ {
		name := fmt.Sprintf("f%d", i)
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(name); err != nil {
			t.Fatal(err)
		}
	}
	h, err := wt.Commit("empty files", &git.CommitOptions{
		Author: &object.Signature{Name: "a", Email: "a@example.com", When: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}

	old := maxCheckoutFiles
	t.Cleanup(func() { maxCheckoutFiles = old })

	maxCheckoutFiles = 5
	if err := checkoutWithinLimit(repo, h, 1<<20); err != nil {
		t.Fatalf("at the cap: %v", err)
	}
	maxCheckoutFiles = 4
	var tooMany errCheckoutTooManyFiles
	if err := checkoutWithinLimit(repo, h, 1<<20); !errors.As(err, &tooMany) {
		t.Fatalf("over the cap: %v, want errCheckoutTooManyFiles", err)
	}
}

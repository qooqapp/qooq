package watcher

import (
	"testing"

	"go.uber.org/zap"
)

// The stack's credential is copied into each path: project's target as
// stored. At startup every target's credential is re-encrypted to the
// current scheme (upgradePlaintextCredentials) and the stack's is not, so the
// two stored strings stop matching though they hold the same token. Compared
// as strings, that was a "project definition changed" — force_rebuild on
// every path: project after every watcher restart.
func TestAWatcherRestartDoesNotRebuildTheStack(t *testing.T) {
	const key = "the-secret-key"
	for _, tc := range []struct {
		name   string
		stored func(t *testing.T) string
	}{
		{"a plaintext credential from before the key was set", func(*testing.T) string { return "ghp_token" }},
		{"an enc:v1: credential", func(t *testing.T) string { return encryptV1(t, "ghp_token", key) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &Watcher{db: newTestDB(t), log: zap.NewNop(), secretKey: key}
			r, err := parseStackManifest([]byte(twoProjectStack))
			if err != nil {
				t.Fatal(err)
			}
			stack := testStack()
			stack.AuthCredential = tc.stored(t)

			if _, _, err := w.reconcileProjects(stack, r); err != nil {
				t.Fatalf("first reconcile: %v", err)
			}
			clearForceRebuild(t, w)

			// The restart.
			if err := w.upgradePlaintextCredentials(); err != nil {
				t.Fatal(err)
			}
			got, err := getTargetByName(w.db, projectTargetName(stack.Name, "db-migrate"))
			if err != nil {
				t.Fatal(err)
			}
			if got.AuthCredential == stack.AuthCredential {
				t.Fatal("setup: the startup upgrade did not re-encrypt the project's copy")
			}

			targets, _, err := w.reconcileProjects(stack, r)
			if err != nil {
				t.Fatalf("reconcile after restart: %v", err)
			}
			if targets["db-migrate"].ForceRebuild {
				t.Error("a restart alone marked the path: project for a rebuild")
			}
		})
	}
}

// A credential that will not decrypt (the key changed) is compared as
// stored: copied over once, and then left alone — never a rebuild every pass.
func TestAnUndecryptableCredentialSettlesInOnePass(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop(), secretKey: "the-secret-key"}
	r, err := parseStackManifest([]byte(twoProjectStack))
	if err != nil {
		t.Fatal(err)
	}
	stack := testStack()
	stack.AuthCredential = encryptV1(t, "ghp_token", "a-key-nobody-has-any-more")

	if _, _, err := w.reconcileProjects(stack, r); err != nil {
		t.Fatal(err)
	}
	clearForceRebuild(t, w)
	if err := w.upgradePlaintextCredentials(); err != nil {
		t.Fatal(err)
	}
	for pass := 1; pass <= 2; pass++ {
		targets, _, err := w.reconcileProjects(stack, r)
		if err != nil {
			t.Fatal(err)
		}
		if targets["db-migrate"].ForceRebuild {
			t.Errorf("pass %d: an undecryptable credential marked the project for a rebuild", pass)
		}
	}
}

func clearForceRebuild(t *testing.T, w *Watcher) {
	t.Helper()
	if err := w.db.Model(&Target{}).Where("1 = 1").Update("force_rebuild", false).Error; err != nil {
		t.Fatal(err)
	}
}

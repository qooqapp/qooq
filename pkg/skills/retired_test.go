package skills

import (
	"os"
	"path/filepath"
	"testing"
)

// A file the previous install wrote and this one no longer ships is removed:
// left behind, an agent reading the skill directory still finds it. A file the
// user added, and a list line naming something outside the skill, are left.
func TestForceInstallRemovesWhatTheSkillNoLongerShips(t *testing.T) {
	dest := t.TempDir()
	skill, _ := Lookup("qooq-deploy")
	if _, err := Install(skill, dest, false); err != nil {
		t.Fatalf("install: %v", err)
	}
	root := filepath.Join(dest, skill.Name)
	outside := filepath.Join(dest, "outside.txt")
	for _, p := range []string{
		filepath.Join(root, "scripts", "retired.sh"),
		filepath.Join(root, "mine.md"),
		outside,
	} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// As if the previous version had shipped scripts/retired.sh.
	list := filepath.Join(root, installedList)
	old, err := os.ReadFile(list)
	if err != nil {
		t.Fatalf("the install left no list of what it wrote: %v", err)
	}
	old = append(old, []byte("scripts/retired.sh\n../outside.txt\n")...)
	if err := os.WriteFile(list, old, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Install(skill, dest, true); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "retired.sh")); !os.IsNotExist(err) {
		t.Error("a file the skill no longer ships is still installed")
	}
	if _, err := os.Stat(filepath.Join(root, "mine.md")); err != nil {
		t.Error("a file the user added was removed")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("a list line naming a file outside the skill removed it")
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "resolve-qooq.sh")); err != nil {
		t.Error("a file the skill still ships is missing")
	}
}

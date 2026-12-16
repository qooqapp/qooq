package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A misspelled section is ignored by a lenient parser, so the app deploys
// without the database it asked for and nothing says why.
func TestParseRejectsUnknownTopLevelKey(t *testing.T) {
	_, err := Parse([]byte("version: 1\napp: x\nservcies:\n  db:\n    type: postgres\n"))
	if err == nil || !strings.Contains(err.Error(), `unknown top-level key "servcies"`) || !strings.Contains(err.Error(), `did you mean "services"`) {
		t.Fatalf("err = %v, want an unknown-key error suggesting services", err)
	}
}

func TestParseAllowsAnchorBlocksAndKnownKeys(t *testing.T) {
	m, err := Parse([]byte("version: 1\napp: x\nx-common: &c\n  A: b\nrun:\n  env: *c\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if m.Run.Env["A"] != "b" {
		t.Errorf("anchor not applied: %v", m.Run.Env)
	}
}

func TestParseRejectsUnknownServiceType(t *testing.T) {
	_, err := Parse([]byte("version: 1\napp: x\nservices:\n  db:\n    type: postgress\n"))
	if err == nil || !strings.Contains(err.Error(), `services.db: unknown type "postgress"`) || !strings.Contains(err.Error(), `did you mean "postgres"`) {
		t.Fatalf("err = %v, want an unknown-type error suggesting postgres", err)
	}
	if _, err := Parse([]byte("version: 1\napp: x\nservices:\n  q:\n    image: rabbitmq:3\n    port: 5672\n")); err != nil {
		t.Errorf("a custom service with an image is fine: %v", err)
	}
	if _, err := Parse([]byte("version: 1\napp: x\nservices:\n  q:\n    port: 5672\n")); err == nil {
		t.Error("a custom service without an image cannot deploy and should not validate")
	}
}

func TestDidYouMeanStaysQuietForFarWords(t *testing.T) {
	if got := didYouMean("completely-different", topLevelKeys); got != "" {
		t.Errorf("suggested %q for an unrelated word", got)
	}
}

func repoWith(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestCompleteBuildDetectsWhenTheManifestDoesNotSay(t *testing.T) {
	m, err := Parse([]byte("version: 1\napp: notes\nservices:\n  db:\n    type: postgres\n"))
	if err != nil {
		t.Fatal(err)
	}
	dir := repoWith(t, map[string]string{"package.json": `{"name":"notes","scripts":{"start":"node server.js"}}`})
	d, err := CompleteBuild(m, dir, "", "", false)
	if err != nil {
		t.Fatalf("CompleteBuild: %v", err)
	}
	if d == nil || m.Build.Template != "node" || len(m.Run.Ports) != 1 || m.Run.Ports[0] != "3000" {
		t.Errorf("build = %+v ports = %v", m.Build, m.Run.Ports)
	}
}

func TestCompleteBuildLeavesAnExplicitBuildAlone(t *testing.T) {
	m, err := Parse([]byte("version: 1\napp: x\nbuild:\n  dockerfile: deploy/Dockerfile\n"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := CompleteBuild(m, repoWith(t, map[string]string{"package.json": `{"name":"x"}`}), "", "", false)
	if err != nil || d != nil || m.Build.Dockerfile != "deploy/Dockerfile" {
		t.Errorf("d=%v err=%v build=%+v", d, err, m.Build)
	}
}

func TestCompleteBuildNamesTheFixWhenNothingIsFound(t *testing.T) {
	m, err := Parse([]byte("version: 1\napp: x\n"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = CompleteBuild(m, repoWith(t, map[string]string{"notes.txt": "x"}), "", "", false)
	if err == nil || !strings.Contains(err.Error(), "no build: section") || !strings.Contains(err.Error(), "static-nginx") {
		t.Fatalf("err = %v", err)
	}
}

// A Python app with no web framework in its requirements is started the way
// its author runs it, not with a uvicorn that is not installed.
func TestDetectPlainPythonRunsTheEntryFile(t *testing.T) {
	d, err := Detect(repoWith(t, map[string]string{"requirements.txt": "requests\n", "app.py": "print(1)\n"}), "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Manifest.Build.TemplateVars["start_cmd"]; got != "python app.py" {
		t.Errorf("start_cmd = %q, want python app.py", got)
	}
	// With uvicorn named, the template's default stays.
	d, err = Detect(repoWith(t, map[string]string{"requirements.txt": "uvicorn\nstarlette\n", "main.py": "x"}), "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Manifest.Build.TemplateVars["start_cmd"]; ok {
		t.Errorf("uvicorn is installed, the default start command should stay: %v", d.Manifest.Build.TemplateVars)
	}
}

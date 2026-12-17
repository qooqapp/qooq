package manifest

import (
	"os"
	"path/filepath"
	"reflect"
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

// A typo inside a section is as silent as one in a section name: `run.evn`
// parses, is ignored, and the app starts without its environment.
func TestParseRejectsUnknownNestedKeys(t *testing.T) {
	cases := []struct {
		name, body string
		want       []string // substrings the error must contain
	}{
		{"run", "run:\n  evn:\n    A: b\n", []string{`unknown key "run.evn"`, `did you mean "env"`}},
		{"build", "build:\n  templte: go\n", []string{`unknown key "build.templte"`, `did you mean "template"`}},
		{"health", "health:\n  pathh: /healthz\n", []string{`unknown key "health.pathh"`, "known keys under health:", "http"}},
		{"ingress", "ingress:\n  hosts: [a.example.com]\n  prot: 80\n", []string{`unknown key "ingress.prot"`, `did you mean "port"`}},
		{"policy", "policy:\n  restrat: always\n", []string{`unknown key "policy.restrat"`, `did you mean "restart"`}},
		{"requests", "requests:\n  memroy: 256Mi\n", []string{`unknown key "requests.memroy"`, `did you mean "memory"`}},
		{"limits", "limits:\n  cpus: 1\n", []string{`unknown key "limits.cpus"`, `did you mean "cpu"`}},
		{"service", "services:\n  db:\n    tpye: postgres\n    image: postgres:16\n", []string{`unknown key "services.db.tpye"`, `did you mean "type"`, "known keys under services.<name>:"}},
		{"service storage", "services:\n  db:\n    type: postgres\n    storage:\n      volum: pgdata\n", []string{`unknown key "services.db.storage.volum"`, `did you mean "volume"`}},
		{"service health", "services:\n  db:\n    type: postgres\n    health:\n      intervall: 5s\n", []string{`unknown key "services.db.health.intervall"`, `did you mean "interval"`}},
		{"input", "inputs:\n  API_KEY:\n    requird: true\n", []string{`unknown key "inputs.API_KEY.requird"`, `did you mean "required"`, "known keys under inputs.<name>:"}},
		{"mount mapping", "run:\n  files:\n    - from: a.toml\n      too: /app/a.toml\n", []string{`unknown key "run.files[0].too"`, `did you mean "to"`, "known keys under run.files[]:"}},
		{"merge key", "x-base: &b\n  intervl: 5s\nhealth:\n  <<: *b\n  http: /\n", []string{`unknown key "health.intervl"`, `did you mean "interval"`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte("version: 1\napp: x\n" + c.body))
			if err == nil {
				t.Fatal("parsed; want an unknown-key error")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("err = %v\nwant it to contain %q", err, w)
				}
			}
		})
	}
}

// The keys of a map field are the user's own names and must never be
// mistaken for typos; x- keys are allowed at every level.
func TestParseLeavesUserNamesAndXKeysAlone(t *testing.T) {
	body := `version: 1
app: x
x-note: anything
build:
  template: go
  template_vars:
    workdir: /srv
run:
  x-comment: a note for another tool
  env:
    evn: looks-like-a-typo-but-is-a-variable-name
    TYPE: fine
  files:
    - ./a.toml:/app/a.toml
services:
  tpye:
    type: redis
    x-owner: team
inputs:
  requird:
    description: an input whose name happens to look like a field
health:
  http: /healthz
`
	m, err := Parse([]byte(body))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if m.Run.Env["evn"] == "" || m.Services["tpye"].Type != "redis" {
		t.Errorf("user-named keys were not kept: env=%v services=%v", m.Run.Env, m.Services)
	}
}

// Several typos come back in one error, top-level first, so one edit fixes
// them all.
func TestParseReportsEveryUnknownKeyAtOnce(t *testing.T) {
	_, err := Parse([]byte("version: 1\napp: x\nrun:\n  evn: {}\nservcies: {}\nbuild:\n  templte: go\n"))
	if err == nil {
		t.Fatal("parsed")
	}
	msg := err.Error()
	for _, w := range []string{`"servcies"`, `"run.evn"`, `"build.templte"`} {
		if !strings.Contains(msg, w) {
			t.Errorf("err = %v, missing %s", err, w)
		}
	}
	if strings.Index(msg, "servcies") > strings.Index(msg, "run.evn") {
		t.Errorf("top-level key should be reported first: %v", err)
	}
}

// The known keys come from the structs, so a field added later is accepted
// without touching the strict check.
func TestKnownKeysFollowTheStructs(t *testing.T) {
	for _, k := range []string{"env", "env_file", "files", "volumes", "ports", "command"} {
		if !contains(yamlKeys(reflect.TypeOf(Run{})), k) {
			t.Errorf("run key %q missing from the derived list", k)
		}
	}
	type withInline struct {
		Health `yaml:",inline"`
		Extra  string `yaml:"extra"`
		hidden string //nolint:unused // proves unexported fields are skipped
	}
	got := yamlKeys(reflect.TypeOf(withInline{}))
	if !contains(got, "http") || !contains(got, "extra") || contains(got, "hidden") {
		t.Errorf("yamlKeys = %v", got)
	}
}

// Every manifest shipped with the repo must still parse under the strict
// check: they are what people copy.
func TestShippedManifestsParse(t *testing.T) {
	var paths []string
	for _, pattern := range []string{"../../examples/*/qooq.yaml", "../../examples/*/*/qooq.yaml", "../../docs/qooq.reference*.yaml"} {
		m, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, m...)
	}
	if len(paths) < 5 {
		t.Fatalf("found only %d manifests; did the examples move?", len(paths))
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Parse(data); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// A merge key inside a user-named map merges entries into it; it is not an
// entry called "<<". The merged values are still checked.
func TestParseMergeKeysInUserNamedMaps(t *testing.T) {
	ok := []string{
		"x-svc: &svc\n  cache:\n    type: redis\nservices:\n  <<: *svc\n  db:\n    type: postgres\n",
		"x-a: &a\n  q:\n    type: redis\nx-b: &b\n  r:\n    type: redis\nservices:\n  <<: [*a, *b]\n",
		"x-in: &in\n  API_KEY:\n    required: true\ninputs:\n  <<: *in\n  HOST:\n    default: localhost\n",
	}
	for _, body := range ok {
		m, err := Parse([]byte("version: 1\napp: x\n" + body))
		if err != nil {
			t.Errorf("Parse(%q): %v", body, err)
			continue
		}
		if _, bad := m.Services["<<"]; bad {
			t.Errorf("merge key decoded as a service: %v", m.Services)
		}
	}
	bad := map[string]string{
		"x-svc: &svc\n  cache:\n    tpye: redis\n    image: redis:7\nservices:\n  <<: *svc\n":             `unknown key "services.cache.tpye"`,
		"x-in: &in\n  API_KEY:\n    requird: true\ninputs:\n  <<: *in\n  HOST:\n    default: localhost\n": `unknown key "inputs.API_KEY.requird"`,
	}
	for body, want := range bad {
		if _, err := Parse([]byte("version: 1\napp: x\n" + body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%q) err = %v, want %s", body, err, want)
		}
	}
}

package watcher

import (
	"strings"
	"testing"
)

func TestRenderDockerfileDefaults(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"static-nginx", "FROM nginx:alpine"},
		{"go", "FROM golang:1.25-alpine AS build"},
		{"node", "FROM node:20-alpine"},
		{"python", "FROM python:3.12-slim"},
		{"go-react", "FROM node:20-alpine AS webbuild"},
	}
	for _, c := range cases {
		out, err := renderDockerfile(c.name, nil, "")
		if err != nil {
			t.Fatalf("renderDockerfile(%q, nil): %v", c.name, err)
		}
		if !strings.Contains(out, c.want) {
			t.Errorf("renderDockerfile(%q) = %q, want to contain %q", c.name, out, c.want)
		}
	}
}

func TestRenderDockerfileUserVarsOverrideDefaults(t *testing.T) {
	out, err := renderDockerfile("go", map[string]string{"go_version": "1.24"}, "")
	if err != nil {
		t.Fatalf("renderDockerfile: %v", err)
	}
	if !strings.Contains(out, "FROM golang:1.24-alpine AS build") {
		t.Errorf("go_version override not applied: %q", out)
	}
	// Unrelated defaults still present.
	if !strings.Contains(out, "EXPOSE 8080") {
		t.Errorf("unrelated default (port) should still apply: %q", out)
	}
}

func TestRenderDockerfileUnknownTemplate(t *testing.T) {
	_, err := renderDockerfile("does-not-exist", nil, "")
	if err == nil {
		t.Fatal("unknown template name should error")
	}
	if !strings.Contains(err.Error(), "does-not-exist") {
		t.Errorf("error should mention the bad name: %v", err)
	}
	// Should list available templates so the operator can fix the typo.
	if !strings.Contains(err.Error(), "go") {
		t.Errorf("error should list available templates: %v", err)
	}
}

// A single-file Python app has no requirements.txt and no pyproject.toml. A
// COPY whose sources all match nothing fails the build, so the template's
// dependency COPY must always have one source that exists — the generated
// Dockerfile — and the install step must accept having nothing to install.
func TestPythonTemplateBuildsWithoutDependencyFiles(t *testing.T) {
	d, err := detectManifest(writeRepo(t, map[string]string{"app.py": "print('hi')\n"}), "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != "python" || d.Manifest.Build.TemplateVars["start_cmd"] != "python app.py" {
		t.Fatalf("detected %q with %v, want python started with python app.py", d.Kind, d.Manifest.Build.TemplateVars)
	}
	out, err := renderDockerfile("python", d.Manifest.Build.TemplateVars, "")
	if err != nil {
		t.Fatal(err)
	}
	var copyLine string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "COPY requirements") {
			copyLine = l
		}
	}
	if !strings.Contains(copyLine, generatedDockerfileName) {
		t.Errorf("the dependency COPY has no source that always exists: %q", copyLine)
	}
	if !strings.Contains(out, "nothing to install") || !strings.Contains(out, `CMD python app.py`) {
		t.Errorf("rendered:\n%s", out)
	}
}

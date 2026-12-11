package watcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// A tenant namespace is untrusted on a watcher whose untrusted_repos switch is
// off: its build.command is refused, its mounts are repo-only, and ${env.*}
// does not read the watcher's environment. The same manifest in the operator's
// own namespace keeps the trusted behaviour.
func TestTenantIsAlwaysUntrusted(t *testing.T) {
	t.Setenv("QOOQ_TEST_TENANT_ENV", "the-watchers-value")
	hostDir := t.TempDir()
	hostEnv := filepath.Join(hostDir, "host.env")
	if err := os.WriteFile(hostEnv, []byte("FROM_HOST=yes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ns := map[string]string{"tenant": tenantNS, "operator": "team"}

	t.Run("build.command", func(t *testing.T) {
		for who, namespace := range ns {
			w := testWatcher(t, "open")
			dir := t.TempDir()
			marker := filepath.Join(dir, "ran")
			mf := &manifest{App: "web"}
			mf.Build.Command = []string{"sh", "-c", "touch " + marker}
			tg := &Target{Name: "web", ComponentName: "web", DeploySpec: `{"namespace":"` + namespace + `"}`}
			err := w.runProcessPipeline(context.Background(), tg, dir, "abc1234def", mf, deploySpecFields{})
			_, statErr := os.Stat(marker)
			ran := statErr == nil
			if who == "tenant" {
				if ran || err == nil || !strings.Contains(err.Error(), "build.command is not available") {
					t.Errorf("tenant: ran=%v err=%v, want build.command refused before running", ran, err)
				}
			} else if !ran {
				t.Errorf("operator namespace: build.command did not run (err %v)", err)
			}
		}
	})

	run := func(t *testing.T, namespace string, mf *manifest) error {
		w := testWatcher(t, "open")
		tg := &Target{Name: "web", ComponentName: "web", DeploySpec: `{"namespace":"` + namespace + `"}`}
		_, err := w.applyRunConfig(context.Background(), tg, mf, deploySpecFields{}, t.TempDir(), "abc1234")
		return err
	}
	cases := map[string]func() *manifest{
		"host volume": func() *manifest {
			mf := &manifest{App: "web"}
			mf.Run.Volumes = []manifestMount{{From: filepath.Join(hostDir, "data"), To: "/data"}}
			return mf
		},
		"host env_file": func() *manifest {
			mf := &manifest{App: "web"}
			mf.Run.EnvFile = []string{hostEnv}
			return mf
		},
		"${env.*}": func() *manifest {
			mf := &manifest{App: "web"}
			mf.Run.Env = map[string]string{"X": "${env.QOOQ_TEST_TENANT_ENV}"}
			return mf
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			if err := run(t, tenantNS, mk()); err == nil {
				t.Errorf("tenant: accepted")
			}
			if err := run(t, "team", mk()); err != nil {
				t.Errorf("operator namespace: %v", err)
			}
		})
	}

	t.Run("file:// repo", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		w := &Watcher{}
		r := gin.New()
		r.POST("/v1/targets", w.handleCreateTarget)
		body := `{"name":"x","component_name":"x","repo_url":"file:///srv/git/other.git","deploy_spec":{"namespace":"` + tenantNS + `"}}`
		req := httptest.NewRequest(http.MethodPost, "/v1/targets", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "disk") {
			t.Errorf("tenant file:// repo: %d %s, want 400 naming the disk", rec.Code, rec.Body.String())
		}
	})
}

// untrusted_repos narrowed "open" to a policy that only said "repo-only":
// checkHostPath decides on the flag, so every host path still got through.
func TestNarrowedPolicyRefusesHostPaths(t *testing.T) {
	open, _ := parseMountsPolicy("open")
	w := &Watcher{untrustedRepos: true}
	if err := w.effectiveMountsPolicy(open).checkHostPath("/etc"); err == nil {
		t.Error("untrusted_repos: a host path passed the narrowed policy")
	}
	w = &Watcher{mountsPolicy: open}
	if err := w.mountsPolicyFor(tenantNS).checkHostPath("/etc"); err == nil {
		t.Error("tenant: a host path passed the narrowed policy")
	}
	if err := w.mountsPolicyFor("team").checkHostPath("/etc"); err != nil {
		t.Errorf("operator namespace under open: %v", err)
	}
}

// A tenant is held to repo-only whatever mounts.policy says. Under an
// allowlist the narrowing used to leave the list in place, so every tenant
// could mount the operator's shared host paths. The operator's own
// namespaces keep the allowlist, with untrusted_repos on as well (an
// allowlist is something the operator wrote; untrusted_repos only narrows
// "open").
func TestTenantMountsAreRepoOnlyUnderAnAllowlist(t *testing.T) {
	shared := t.TempDir()
	hostFile := filepath.Join(shared, "app.env")
	if err := os.WriteFile(hostFile, []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, untrusted := range []bool{false, true} {
		w := testWatcher(t, "allowlist:"+shared)
		w.untrustedRepos = untrusted
		w.mountsPolicy = w.effectiveMountsPolicy(w.mountsPolicy) // as OnStart does
		files := []manifestMount{{From: hostFile, To: "/app/app.env"}}

		_, err := w.materializeMounts(componentRef{namespace: tenantNS, name: "web"}, t.TempDir(), "sha", files, nil)
		if err == nil {
			t.Errorf("untrusted_repos=%v: a tenant mounted an allowlisted host path", untrusted)
		}
		if _, err := w.materializeMounts(componentRef{namespace: "team", name: "web"}, t.TempDir(), "sha", files, nil); err != nil {
			t.Errorf("untrusted_repos=%v: operator namespace under its own allowlist: %v", untrusted, err)
		}
		outside := []manifestMount{{From: "/etc/hosts", To: "/app/hosts"}}
		if _, err := w.materializeMounts(componentRef{namespace: "team", name: "web"}, t.TempDir(), "sha", outside, nil); err == nil {
			t.Errorf("untrusted_repos=%v: operator namespace mounted a path outside the allowlist", untrusted)
		}
	}
}

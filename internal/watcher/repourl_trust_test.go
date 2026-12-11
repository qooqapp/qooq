package watcher

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// Under untrusted_repos a repository on the watcher's own disk is refused;
// with it off, the offline product's local bare repos keep working.
func TestUntrustedRepositoriesCannotCloneFromThisMachine(t *testing.T) {
	local := []string{
		"file:///var/lib/qooq/other-user.git",
		"FILE:///srv/git/api.git",
		"/srv/git/api.git",
		"./api.git",
		"../qooq",
	}
	remote := []string{
		"https://github.com/alice/api.git",
		"ssh://git@github.com/alice/api.git",
		"git@github.com:alice/api.git",
	}

	trusted := &Watcher{untrustedRepos: false}
	untrusted := &Watcher{untrustedRepos: true}
	for _, raw := range local {
		if err := trusted.checkRepoURLAllowed(raw, ""); err != nil {
			t.Errorf("trusted watcher refused local %s: %v", raw, err)
		}
		if err := untrusted.checkRepoURLAllowed(raw, ""); err == nil {
			t.Errorf("untrusted watcher accepted local %s", raw)
		}
	}
	for _, raw := range remote {
		if err := untrusted.checkRepoURLAllowed(raw, ""); err != nil {
			t.Errorf("untrusted watcher refused remote %s: %v", raw, err)
		}
	}
}

// Through the real handler, so the check is known to be on the create path and
// before anything is stored (this Watcher has no database to store into).
func TestCreateTargetRefusesALocalRepoWhenUntrusted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := &Watcher{untrustedRepos: true}
	r := gin.New()
	r.POST("/v1/targets", w.handleCreateTarget)
	r.POST("/v1/stacks", w.handleCreateStack)

	for path, body := range map[string]string{
		"/v1/targets": `{"name":"x","component_name":"x","repo_url":"file:///srv/git/other.git"}`,
		"/v1/stacks":  `{"name":"x","repo_url":"/srv/git/other.git"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "disk") {
			t.Errorf("POST %s: %d %s, want 400 naming the disk", path, rec.Code, rec.Body.String())
		}
	}
}

// A stack manifest comes from the repository, so its repo: projects are as
// untrusted as the repository itself.
func TestUntrustedStackCannotNameALocalRepoProject(t *testing.T) {
	r, err := parseStackManifest([]byte(twoProjectStack))
	if err != nil {
		t.Fatal(err)
	}
	stack := testStack()
	api := r.Projects["api"]
	api.Repo = "file:///srv/git/other-user.git"

	w := &Watcher{untrustedRepos: true}
	if _, err := w.desiredProjectTarget(stack, "api", api, w.stackScope(stack, r)); err == nil {
		t.Error("untrusted watcher accepted a stack project on its own disk")
	}
	w = &Watcher{}
	if _, err := w.desiredProjectTarget(stack, "api", api, w.stackScope(stack, r)); err != nil {
		t.Errorf("trusted watcher refused a local stack project: %v", err)
	}
}

// A repo: project URL the endpoint parser rejects used to come back with the
// URL verbatim in the error (url.Error), which becomes the stack's status
// message: userinfo included. Neither that nor the local-disk refusal repeats
// a password.
func TestStackProjectRepoErrorsDoNotRepeatCredentials(t *testing.T) {
	r, err := parseStackManifest([]byte(twoProjectStack))
	if err != nil {
		t.Fatal(err)
	}
	w := &Watcher{untrustedRepos: true, db: newTestDB(t)}
	stack := testStack()
	for _, repo := range []string{
		"https://bot:s3cret-pw@exa mple.test/x.git",
		"file://bot:s3cret-pw@localhost/srv/git/x.git",
	} {
		api := r.Projects["api"]
		api.Repo = repo
		r.Projects["api"] = api
		_, _, err := w.reconcileProjects(stack, r)
		if err == nil {
			t.Fatalf("%s: accepted", repo)
		}
		if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: error repeats the password: %v", repo, err)
		}
	}
}

// A tenant's file:// refusal does not point at untrusted_repos: tenants are
// untrusted whatever that switch says, so turning it off would change nothing.
func TestTenantLocalRepoRefusalDoesNotNameTheSwitch(t *testing.T) {
	w := &Watcher{}
	err := w.checkRepoURLAllowed("file:///srv/git/other.git", tenantNS)
	if err == nil || strings.Contains(err.Error(), "UNTRUSTED_REPOS") || !strings.Contains(err.Error(), "https") {
		t.Errorf("tenant file:// refusal = %v, want one that says https and not the switch", err)
	}
	w = &Watcher{untrustedRepos: true}
	if err := w.checkRepoURLAllowed("file:///srv/git/other.git", "team"); err == nil || !strings.Contains(err.Error(), "UNTRUSTED_REPOS") {
		t.Errorf("operator namespace under untrusted_repos = %v, want it to name the switch", err)
	}
}

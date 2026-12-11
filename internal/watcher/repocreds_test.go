package watcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

func repoCredsWatcher(t *testing.T) (*Watcher, *gin.Engine) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := testWatcherWithDB(t)
	w.secretKey = "a-test-passphrase"
	r := gin.New()
	r.POST("/v1/targets", w.handleCreateTarget)
	r.GET("/v1/targets", w.handleListTargets)
	r.POST("/v1/stacks", w.handleCreateStack)
	r.GET("/v1/stacks", w.handleListStacks)
	return w, r
}

func postJSON(r *gin.Engine, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// basicAuthGit wraps the git HTTP server so it only answers user/pass.
func basicAuthGit(t *testing.T, user, pass string) *httptest.Server {
	t.Helper()
	inner, _ := gitHTTPServer(t)
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != user || p != pass {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, inner.URL+r.URL.RequestURI(), r.Body)
		req.Header = r.Header.Clone()
		req.ContentLength = r.ContentLength
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		buf := make([]byte, 32<<10)
		for {
			n, err := resp.Body.Read(buf)
			_, _ = w.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}))
	t.Cleanup(hs.Close)
	return hs
}

// Credentials written into a new target's https repo_url are stored encrypted
// as auth_type=basic, the stored URL is clean, and the clone still
// authenticates with exactly the user and password the URL carried.
func TestRepoURLCredentialsMoveToAnEncryptedCredential(t *testing.T) {
	srv := basicAuthGit(t, "deploy-bot", "p@ss:word")
	w, r := repoCredsWatcher(t)
	host := strings.TrimPrefix(srv.URL, "http://")
	url := "http://deploy-bot:p%40ss%3Aword@" + host + "/repo"

	rec := postJSON(r, "/v1/targets", `{"name":"web","component_name":"web","repo_url":"`+url+`","branch":"master"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "p@ss") || strings.Contains(rec.Body.String(), "p%40ss") {
		t.Errorf("the create response carries the password: %s", rec.Body.String())
	}

	stored, err := getTargetByName(w.db, "web")
	if err != nil {
		t.Fatal(err)
	}
	if stored.RepoURL != "http://"+host+"/repo" {
		t.Errorf("stored repo_url = %q, want it without userinfo", stored.RepoURL)
	}
	if stored.AuthType != AuthTypeBasic || !isEncrypted(stored.AuthCredential) {
		t.Errorf("stored auth = %q / encrypted %v, want basic and encrypted", stored.AuthType, isEncrypted(stored.AuthCredential))
	}

	// What the sweep does: decrypt, then clone.
	if err := w.decryptTarget(stored); err != nil {
		t.Fatal(err)
	}
	if _, err := cloneBranch(stored, t.TempDir(), gitAuth{}); err != nil {
		t.Fatalf("clone with the moved credential: %v", err)
	}
	// The server does check: without the credential the clone is refused.
	anon := *stored
	anon.AuthType, anon.AuthCredential = AuthTypeNone, ""
	if _, err := cloneBranch(&anon, t.TempDir(), gitAuth{}); err == nil {
		t.Fatal("the test server let an anonymous clone through; the check above proves nothing")
	}
}

// A user-only userinfo (a token used as the user name) moves too.
func TestSplitRepoURLCredentials(t *testing.T) {
	cases := []struct{ in, clean, cred string }{
		{"https://tok3n@github.com/o/r.git", "https://github.com/o/r.git", "tok3n"},
		{"https://x-access-token:abc@github.com/o/r", "https://github.com/o/r", "x-access-token:abc"},
		{"HTTPS://u:p@host:8443/a/b", "https://host:8443/a/b", "u:p"},
	}
	for _, c := range cases {
		clean, cred, ok := splitRepoURLCredentials(c.in)
		if !ok || clean != c.clean || cred != c.cred {
			t.Errorf("%s: %q %q %v, want %q %q", c.in, clean, cred, ok, c.clean, c.cred)
		}
	}
	// The user in an ssh URL is the login, not a credential.
	for _, raw := range []string{"ssh://git@github.com/o/r.git", "git@github.com:o/r.git", "https://github.com/o/r"} {
		if _, _, ok := splitRepoURLCredentials(raw); ok {
			t.Errorf("%s: split, want left alone", raw)
		}
	}
}

// Credentials in the URL and in auth_credential (or another auth_type) is
// ambiguous, and refused; the stack create path follows the same rule.
func TestRepoURLCredentialsGivenTwiceAreRefused(t *testing.T) {
	_, r := repoCredsWatcher(t)
	for _, c := range []struct{ path, body string }{
		{"/v1/targets", `{"name":"a","component_name":"a","repo_url":"https://u:p@example.test/r","auth_type":"token","auth_credential":"t"}`},
		{"/v1/targets", `{"name":"b","component_name":"b","repo_url":"https://u:p@example.test/r","auth_credential":"t"}`},
		{"/v1/targets", `{"name":"c","component_name":"c","repo_url":"https://u:p@example.test/r","auth_type":"ssh-key"}`},
		{"/v1/stacks", `{"name":"d","repo_url":"https://u:p@example.test/r","auth_type":"token","auth_credential":"t"}`},
	} {
		rec := postJSON(r, c.path, c.body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "one place") {
			t.Errorf("POST %s %s: %d %s, want 400", c.path, c.body, rec.Code, rec.Body.String())
		}
	}
}

// A stack's own repository gets the same treatment.
func TestStackRepoURLCredentialsMove(t *testing.T) {
	w, r := repoCredsWatcher(t)
	rec := postJSON(r, "/v1/stacks", `{"name":"shop","repo_url":"https://u:s3cret@example.test/stack.git"}`)
	if rec.Code != http.StatusCreated || strings.Contains(rec.Body.String(), "s3cret") {
		t.Fatalf("create stack: %d %s", rec.Code, rec.Body.String())
	}
	stack, err := getStackByName(w.db, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if stack.RepoURL != "https://example.test/stack.git" || stack.AuthType != AuthTypeBasic || !isEncrypted(stack.AuthCredential) {
		t.Errorf("stored stack = %q %q encrypted=%v", stack.RepoURL, stack.AuthType, isEncrypted(stack.AuthCredential))
	}
}

// Rows written before the move keep their URL; the API never shows its
// userinfo.
func TestLegacyRepoURLCredentialsAreMaskedInResponses(t *testing.T) {
	w, r := repoCredsWatcher(t)
	if err := w.db.Create(&Target{Name: "old", ComponentName: "old", RepoURL: "https://u:legacys3cret@example.test/r.git", Branch: "main"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := w.db.Create(&Stack{Name: "olds", RepoURL: "https://tokenonly@example.test/s.git", Branch: "main"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/targets", "/v1/stacks"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, "legacys3cret") || strings.Contains(body, "tokenonly") {
			t.Errorf("GET %s: %d %s", path, rec.Code, body)
		}
		var list []map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &list)
		if len(list) != 1 || !strings.HasPrefix(list[0]["repo_url"].(string), "https://***@example.test/") {
			t.Errorf("GET %s: repo_url not masked: %v", path, list)
		}
	}
	if got := redactRepoURL("ssh://git:pw@host/r"); got != "ssh://git:***@host/r" {
		t.Errorf("ssh password: %q", got)
	}
	if got := redactRepoURL("git@github.com:o/r.git"); got != "git@github.com:o/r.git" {
		t.Errorf("scp-style: %q", got)
	}
}

// An empty userinfo (https://@host/x) carries no credential: the target is
// created without one, with the "@" gone, rather than as auth_type=basic
// with an empty user and password.
func TestEmptyRepoURLUserinfoIsNoCredential(t *testing.T) {
	w, r := repoCredsWatcher(t)
	for i, raw := range []string{"https://@example.test/r", "https://:@example.test/r"} {
		name := fmt.Sprintf("web%d", i)
		rec := postJSON(r, "/v1/targets", `{"name":"`+name+`","component_name":"`+name+`","repo_url":"`+raw+`"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: create = %d %s", raw, rec.Code, rec.Body.String())
		}
		stored, err := getTargetByName(w.db, name)
		if err != nil {
			t.Fatal(err)
		}
		if stored.AuthType == AuthTypeBasic || stored.AuthCredential != "" {
			t.Errorf("%s: stored auth = %q %q, want none", raw, stored.AuthType, stored.AuthCredential)
		}
		if stored.RepoURL != "https://example.test/r" {
			t.Errorf("%s: stored repo_url = %q, want it without the empty userinfo", raw, stored.RepoURL)
		}
	}
}

// After the move above the URL has no userinfo left to mask, so a failure
// message that echoes the credential the URL used to carry is masked from
// auth_credential: what recordFailure stores, and the build log.
func TestRecordFailureMasksABasicCredential(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop()}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: "https://example.test/r", Branch: "main",
		AuthType: AuthTypeBasic, AuthCredential: "deploy-bot:p@ss:w0rd"}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	w.recordFailure(tg, errors.New("clone https://deploy-bot:p%40ss%3Aw0rd@example.test/r: auth deploy-bot:p@ss:w0rd rejected, p@ss:w0rd"))
	w.recordBuildLog(tg, "using password p@ss:w0rd\n")
	row, err := getTargetByName(w.db, "web")
	if err != nil {
		t.Fatal(err)
	}
	for what, got := range map[string]string{"last_build_error": row.LastBuildError, "last_build_log": row.LastBuildLog} {
		if strings.Contains(got, "w0rd") || strings.Contains(got, "%40ss") {
			t.Errorf("%s carries the password: %q", what, got)
		}
	}
}

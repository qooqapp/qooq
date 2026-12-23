package controlclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A scoped token's refusal carries what was asked and what the token lacks.
// The fields are new and optional: Message keeps its old shape so nothing
// matching on it changes, and a body without them leaves them empty.
func TestAPIErrorCarriesTheEnvelopeFields(t *testing.T) {
	bodies := map[string]string{
		"/apis/v1/accounts/acme/projects":                               `{"error":{"code":"token_forbidden","message":"","action":"project.list","target":"acme","missing":"action"}}`,
		"/apis/v1/accounts/acme/namespaces/prod/projects/api/source":    `{"error":{"code":"token_forbidden","message":"prod/api is outside this token's scope","action":"project.deploy","target":"prod/api","missing":"scope"}}`,
		"/apis/v1/accounts/acme/namespaces/prod/projects/api/logs":      `{"error":{"code":"forbidden","message":"no"}}`,
		"/apis/v1/accounts/acme/namespaces/prod/projects/api/build-log": `not json at all`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(bodies[r.URL.Path]))
	}))
	defer srv.Close()
	c := New(srv.URL, WithToken("tok"))
	ctx := context.Background()

	as := func(err error) *APIError {
		t.Helper()
		var e *APIError
		if !errors.As(err, &e) {
			t.Fatalf("not an APIError: %v", err)
		}
		return e
	}

	_, err := c.ListProjects(ctx, "acme")
	e := as(err)
	if e.Code != "token_forbidden" || e.Action != "project.list" || e.Target != "acme" || e.Missing != "action" || e.Detail != "" {
		t.Errorf("list: %+v", e)
	}

	_, err = c.UploadProjectSource(ctx, "acme", "prod", "api", strings.NewReader("x"), 1, false)
	e = as(err)
	if e.Missing != "scope" || e.Target != "prod/api" || e.Detail != "prod/api is outside this token's scope" {
		t.Errorf("upload (streamed path): %+v", e)
	}
	if e.Message != "token_forbidden: prod/api is outside this token's scope" {
		t.Errorf("Message changed shape: %q", e.Message)
	}

	_, err = c.AppLogs(ctx, "acme", "prod", "api", 10, false)
	e = as(err)
	if e.Code != "forbidden" || e.Detail != "no" || e.Action != "" || e.Target != "" || e.Missing != "" {
		t.Errorf("logs (older envelope): %+v", e)
	}

	_, err = c.BuildLog(ctx, "acme", "prod", "api")
	e = as(err)
	if e.Code != "" || e.Missing != "" || e.Message != "not json at all" || e.StatusCode != 403 {
		t.Errorf("non-JSON body: %+v", e)
	}
}

func TestTokenInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/v1/token" || r.Header.Get("Authorization") != "Bearer fake-tok" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"account":"acme","name":"ci","preset":"deployer","actions":["a"],"scopes":["prod/*"],"effective_actions":["project.list","project.deploy"],"expires_at":"2030-01-02T03:04:05Z"}`))
	}))
	defer srv.Close()
	info, err := New(srv.URL, WithToken("fake-tok")).Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.Account != "acme" || info.Preset != "deployer" || len(info.EffectiveActions) != 2 || info.ExpiresAt == nil || info.ExpiresAt.Year() != 2030 {
		t.Fatalf("unexpected: %+v", info)
	}
	if _, err := New(srv.URL, WithToken("wrong")).Token(context.Background()); StatusCode(err) != http.StatusNotFound {
		t.Fatalf("want 404, got %v", err)
	}
}

func TestCLIExchangeTellsAnOldServerFromAnEmptyGrant(t *testing.T) {
	bodies := map[string]string{
		"old":   `{"token":"fake-tok","account":"acme","user":"A"}`,
		"empty": `{"token":"fake-tok","account":"acme","user":"A","token_id":"t1","preset":"custom","actions":[],"scopes":["account"],"expires_at":null}`,
		"new":   `{"token":"fake-tok","account":"acme","user":"A","token_id":"t1","name":"CLI","preset":"deployer","actions":["project.deploy"],"scopes":["project:prod/*"],"expires_at":"2030-01-02T03:04:05Z","effective_actions":["project.deploy"]}`,
	}
	get := func(k string) *CLITokenResponse {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(bodies[k]))
		}))
		defer srv.Close()
		out, err := New(srv.URL).ExchangeCLIToken(context.Background(), "c", "v")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if old := get("old"); old.Actions != nil || old.TokenID != "" {
		t.Errorf("old server: %+v", old)
	}
	if e := get("empty"); e.Actions == nil || len(e.Actions) != 0 || e.ExpiresAt != nil {
		t.Errorf("empty grant: %+v", e)
	}
	n := get("new")
	if n.TokenID != "t1" || n.Preset != "deployer" || len(n.Scopes) != 1 || n.ExpiresAt == nil || len(n.EffectiveActions) != 1 {
		t.Errorf("new server: %+v", n)
	}
}

func TestRevokeTokenRevokesTheBearer(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	if err := New(srv.URL, WithToken("fake-tok")).RevokeToken(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got != "DELETE /apis/v1/token Bearer fake-tok" {
		t.Fatalf("request: %q", got)
	}
}

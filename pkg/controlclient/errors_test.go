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

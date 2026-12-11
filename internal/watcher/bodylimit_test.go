package watcher

import (
	"bytes"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/qooqapp/qooq/internal/httplimit"
)

// The watcher's routes as registered in production.
func bodyLimitRouter(t *testing.T) (*Watcher, *gin.Engine) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := testWatcherWithDB(t)
	w.uploadsDir = t.TempDir()
	r := gin.New()
	w.registerRoutes(r)
	return w, r
}

func send(r *gin.Engine, method, path, contentType string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// A JSON body over the cap is a 413 on the watcher's JSON routes.
func TestWatcherJSONBodyOverTheCapIs413(t *testing.T) {
	_, r := bodyLimitRouter(t)
	big := []byte(`{"name":"web","component_name":"web","repo_url":"https://example.test/r","pad":"` +
		strings.Repeat("x", httplimit.MaxJSONBodyBytes) + `"}`)
	for _, rt := range []struct{ method, path string }{
		{http.MethodPost, "/v1/targets"},
		{http.MethodPut, "/v1/targets/web"},
		{http.MethodPost, "/v1/stacks"},
		{http.MethodPut, "/v1/namespaces/team/secrets/X"},
		{http.MethodPut, "/v1/targets/web/quota-hold"},
	} {
		if rec := send(r, rt.method, rt.path, "application/json", big); rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s %s: %d %.200s, want 413", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}
	small := []byte(`{"name":"web","component_name":"web","repo_url":"https://example.test/r"}`)
	if rec := send(r, http.MethodPost, "/v1/targets", "application/json", small); rec.Code != http.StatusCreated {
		t.Errorf("POST /v1/targets under the cap: %d %s", rec.Code, rec.Body.String())
	}
}

// A manifest over its 1 MiB cap is refused with 413, not cut short and
// parsed; one under it is accepted.
func TestPutManifestOverTheCapIs413(t *testing.T) {
	w, r := bodyLimitRouter(t)
	if err := w.db.Create(&Target{Name: "web", ComponentName: "web", RepoURL: "https://example.test/r", Branch: "main"}).Error; err != nil {
		t.Fatal(err)
	}
	valid := "version: 1\napp: web\n"
	// Valid YAML at any length: truncating it at the cap would still parse,
	// which is exactly what made the old truncation silent.
	big := []byte(valid + "# " + strings.Repeat("x", maxManifestBytes) + "\n")
	if rec := send(r, http.MethodPut, "/v1/targets/web/manifest", "application/yaml", big); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("PUT manifest over the cap: %d %.200s, want 413", rec.Code, rec.Body.String())
	}
	if rec := send(r, http.MethodPut, "/v1/targets/web/manifest", "application/yaml", []byte(valid)); rec.Code != http.StatusOK {
		t.Fatalf("PUT manifest under the cap: %d %s", rec.Code, rec.Body.String())
	}
}

// The source upload streams a tar.gz and keeps its own, larger cap: an
// archive bigger than the JSON cap is still accepted.
func TestSourceUploadIsNotCappedAtTheJSONLimit(t *testing.T) {
	_, r := bodyLimitRouter(t)
	if rec := send(r, http.MethodPost, "/v1/targets", "application/json",
		[]byte(`{"name":"up","deploy_mode":"upload","component_name":"up"}`)); rec.Code != http.StatusCreated {
		t.Fatalf("create upload target: %d %s", rec.Code, rec.Body.String())
	}
	noise := make([]byte, httplimit.MaxJSONBodyBytes+1<<20) // incompressible
	if _, err := rand.Read(noise); err != nil {
		t.Fatal(err)
	}
	archive := makeTarGz(t, file("Dockerfile", "FROM scratch\n"), file("blob.bin", string(noise)))
	if len(archive) <= httplimit.MaxJSONBodyBytes {
		t.Fatalf("archive is only %d bytes", len(archive))
	}
	rec := send(r, http.MethodPut, "/v1/targets/up/source", "application/gzip", archive)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("upload over the JSON cap: %d %.300s, want 202", rec.Code, rec.Body.String())
	}
}

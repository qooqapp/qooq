package watcher

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/qooqapp/qooq/internal/version"
	"github.com/qooqapp/qooq/pkg/watcherclient"
)

func versionRouter(t *testing.T, token string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := testWatcherWithDB(t)
	w.httpToken = token
	r := gin.New()
	w.registerRoutes(r)
	return r
}

// GET /v1/version reports the injected build values, the same ones
// `qooq-watcher -version` prints.
func TestVersionEndpointReportsTheInjectedBuild(t *testing.T) {
	oldV, oldC := version.Version, version.Commit
	t.Cleanup(func() { version.Version, version.Commit = oldV, oldC })
	version.Version, version.Commit = "9.8.7", "0123456789abcdef"

	srv := httptest.NewServer(versionRouter(t, "s3cret"))
	defer srv.Close()

	got, err := watcherclient.New(srv.URL, watcherclient.WithToken("s3cret")).Version(context.Background())
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if got.Version != "9.8.7" || got.Commit != "0123456" {
		t.Fatalf("got %+v, want version 9.8.7 commit 0123456", got)
	}
}

// An uninjected build says "dev" rather than inventing a release.
func TestVersionEndpointSaysDevWhenNotInjected(t *testing.T) {
	oldV := version.Version
	t.Cleanup(func() { version.Version = oldV })
	version.Version = "dev"

	rec := httptest.NewRecorder()
	versionRouter(t, "").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/version", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["version"] != "dev" {
		t.Fatalf("version = %v, want dev", body["version"])
	}
	if _, ok := body["commit"]; !ok {
		t.Fatalf("commit key missing: %s", rec.Body)
	}
}

// It sits behind the same auth as the rest of /v1.
func TestVersionEndpointNeedsTheToken(t *testing.T) {
	rec := httptest.NewRecorder()
	versionRouter(t, "s3cret").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/version", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
}

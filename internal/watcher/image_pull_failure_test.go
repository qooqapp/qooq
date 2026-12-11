package watcher

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/qooqapp/qooq/pkg/client"
)

// qooqd now fails a pull whose stream carried an error (it used to answer
// 200 with whatever older copy was on the host). An image target whose new
// digest could not be pulled must record the failure, not deploy and report
// success.
func TestImageTargetWhosePullFailsIsNotASuccess(t *testing.T) {
	quickTimeouts(t, time.Second, time.Second, 5*time.Millisecond)
	quickStable(t, 20*time.Millisecond)
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/images/digest":
			_ = json.NewEncoder(w).Encode(client.ImageDigestResponse{Digest: "sha256:new"})
		case "/v1/images/pull":
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(client.ErrorResponse{Error: "internal server error"})
		default:
			_ = json.NewEncoder(w).Encode(client.ComponentResponse{ID: "c1", Phase: "Running", ContainerID: "k1"})
		}
	}))
	t.Cleanup(srv.Close)

	db := newTestDB(t)
	tg := &Target{
		Name: "web", ComponentName: "web", DeployMode: DeployModeImage,
		ImageRef: "web:1.2", LastImageDigest: "sha256:old",
		LastBuildStatus: BuildStatusSuccess, LastBuildAt: time.Now().Add(-time.Hour),
	}
	if err := db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	w := &Watcher{client: client.New(srv.URL), db: db, log: zap.NewNop()}

	w.checkAndMaybeDeployImage(context.Background(), tg)

	if upserted(asked) {
		t.Errorf("deployed although the pull failed; asked: %v", asked)
	}
	var row Target
	if err := db.First(&row, tg.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.LastBuildStatus != BuildStatusFailed {
		t.Errorf("status = %q, want failed", row.LastBuildStatus)
	}
	if row.LastImageDigest != "sha256:old" {
		t.Errorf("LastImageDigest = %q, want the old one kept", row.LastImageDigest)
	}
}

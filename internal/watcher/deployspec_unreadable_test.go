package watcher

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// A deploy_spec that does not parse has no namespace, and an empty namespace
// reads as "not a tenant" everywhere: a tenant's target with a broken row
// would be cloned without the tenant's limits and built as trusted. Nothing
// may contact its remote or build it.
func TestATargetWithAnUnreadableDeploySpecIsNotActedOn(t *testing.T) {
	var hits atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer remote.Close()

	w := &Watcher{db: newTestDB(t), log: zap.NewNop()}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: remote.URL + "/repo.git", Branch: "main",
		DeploySpec: `{"namespace": "acme--prod"`} // truncated row
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}

	if err := w.checkAndMaybeBuild(context.Background(), tg); !errors.Is(err, errDeploySpecUnreadable) {
		t.Fatalf("checkAndMaybeBuild: %v, want errDeploySpecUnreadable", err)
	}
	if err := w.runPipeline(context.Background(), tg); !errors.Is(err, errDeploySpecUnreadable) {
		t.Fatalf("runPipeline: %v, want errDeploySpecUnreadable", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the remote was contacted %d times", n)
	}
	var row Target
	if err := w.db.First(&row, tg.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.LastBuildStatus != "failed" {
		t.Errorf("status = %q, want failed with the reason", row.LastBuildStatus)
	}

	// The image mode: w.client is nil, so reaching qooqd at all would panic.
	img := &Target{Name: "img", ComponentName: "img", DeployMode: DeployModeImage, ImageRef: "nginx:alpine",
		DeploySpec: `not json`}
	if err := w.db.Create(img).Error; err != nil {
		t.Fatal(err)
	}
	w.checkAndMaybeDeployImage(context.Background(), img)
	var imgRow Target
	if err := w.db.First(&imgRow, img.ID).Error; err != nil {
		t.Fatal(err)
	}
	if imgRow.LastBuildStatus != "failed" {
		t.Errorf("image target status = %q, want failed", imgRow.LastBuildStatus)
	}
}

// With the namespace unknown, the lifecycle routes would find "app" in
// default: the operator's component. They refuse instead, and the row can
// still be deleted on its own.
func TestLifecycleRoutesDoNotTouchTheDefaultComponentForABrokenRow(t *testing.T) {
	d := deployedStub(0) // "app" running in default
	w, tg := lifecycleWatcher(t, d)
	if err := w.db.Model(tg).Update("deploy_spec", `{"namespace": "acme--prod"`).Error; err != nil {
		t.Fatal(err)
	}
	r := lifecycleRouter(w)
	for _, path := range []string{"/v1/targets/app/stop", "/v1/targets/app/start"} {
		if rec := call(r, http.MethodPost, path); rec.Code != http.StatusConflict {
			t.Errorf("POST %s: %d, want 409", path, rec.Code)
		}
	}
	if rec := call(r, http.MethodDelete, "/v1/targets/app"); rec.Code != http.StatusConflict {
		t.Errorf("DELETE: %d, want 409", rec.Code)
	}
	for _, req := range d.requests {
		if !strings.HasPrefix(req, "GET ") {
			t.Errorf("the daemon was asked to %s", req)
		}
	}
	if !targetExists(t, w, "app") {
		t.Fatal("refused delete removed the row")
	}
	if rec := call(r, http.MethodDelete, "/v1/targets/app?keep_component=1"); rec.Code/100 != 2 {
		t.Errorf("DELETE keep_component=1: %d", rec.Code)
	}
	if targetExists(t, w, "app") {
		t.Error("the row is still there")
	}
}

// The deploy endpoint refuses too: it is the image deploy's entry point.
func TestTheDeployEndpointRefusesABrokenRow(t *testing.T) {
	w, tg := lifecycleWatcher(t, deployedStub(0))
	if err := w.db.Model(tg).Updates(map[string]any{"deploy_spec": "not json", "deploy_mode": DeployModeImage, "image_ref": "nginx:alpine"}).Error; err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/v1/targets/:name/deploy", w.handleDeployTarget)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/targets/app/deploy", strings.NewReader(`{"image":"nginx:alpine"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Errorf("deploy: %d %s, want 409", rec.Code, rec.Body.String())
	}
}

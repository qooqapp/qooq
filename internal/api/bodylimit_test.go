package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qooqapp/qooq/internal/httplimit"
	"github.com/qooqapp/qooq/internal/runtime"
)

func paddedDeployBody(pad int) string {
	return `{"name":"web","image":"nginx:alpine","pad":"` + strings.Repeat("x", pad) + `"}`
}

// A JSON body over httplimit.MaxJSONBodyBytes is refused with 413 on every
// JSON route, instead of being decoded into memory; one under it is not.
func TestJSONBodyOverTheCapIs413(t *testing.T) {
	h := newTestHandler(newTestService(t, nil))
	routes := []struct{ method, path string }{
		{http.MethodPost, "/v1/components/"},
		{http.MethodPut, "/v1/components/"},
		{http.MethodPut, "/v1/reservations/"},
		{http.MethodPost, "/v1/groups/"},
		{http.MethodPost, "/v1/images/pull"},
		{http.MethodPost, "/v1/images/push"},
		{http.MethodPost, "/v1/images/digest"},
	}
	for _, rt := range routes {
		req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(paddedDeployBody(httplimit.MaxJSONBodyBytes)))
		req.Host = "127.0.0.1:7777"
		req.Header.Set("Content-Type", "application/json")
		if rec := serve(h, req); rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s %s over the cap: %d %s, want 413", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/components/", strings.NewReader(paddedDeployBody(httplimit.MaxJSONBodyBytes-1024)))
	req.Host = "127.0.0.1:7777"
	req.Header.Set("Content-Type", "application/json")
	if rec := serve(h, req); rec.Code == http.StatusRequestEntityTooLarge || rec.Code == http.StatusBadRequest {
		t.Errorf("POST /v1/components under the cap: %d %s", rec.Code, rec.Body.String())
	}
}

type countingLoadRuntime struct {
	*fakeRuntime
	read int64
}

func (c *countingLoadRuntime) LoadImage(_ context.Context, r io.Reader) ([]runtime.ImageID, error) {
	n, err := io.Copy(io.Discard, r)
	c.read = n
	return nil, err
}

// The image load stream is not a JSON route: it is read past the JSON cap.
func TestImageLoadIsNotCappedAtTheJSONLimit(t *testing.T) {
	rt := &countingLoadRuntime{fakeRuntime: &fakeRuntime{}}
	h := newTestHandler(newTestService(t, rt))
	size := int64(httplimit.MaxJSONBodyBytes) + 1<<20
	req := httptest.NewRequest(http.MethodPost, "/v1/images/load", bytes.NewReader(make([]byte, size)))
	req.Host = "127.0.0.1:7777"
	rec := serve(h, req)
	if rt.read != size {
		t.Errorf("load read %d of %d bytes (%d %s)", rt.read, size, rec.Code, rec.Body.String())
	}
}

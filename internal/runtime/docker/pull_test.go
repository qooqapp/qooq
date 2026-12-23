package docker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/docker/docker/client"

	"github.com/qooqapp/qooq/internal/runtime"
)

// pullAdapter is an Adapter talking to a stand-in engine that answers the
// pull with stream and has an older copy of every image on hand.
func pullAdapter(t *testing.T, stream string) *Adapter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/images/create"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, stream)
		case strings.HasSuffix(r.URL.Path, "/json") && strings.Contains(r.URL.Path, "/images/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"Id":"sha256:stale"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	cli, err := client.NewClientWithOpts(client.WithHost(srv.URL), client.WithHTTPClient(srv.Client()), client.WithVersion("1.43"))
	if err != nil {
		t.Fatal(err)
	}
	return &Adapter{cli: cli}
}

// The engine answers a failed pull with 200 and puts the failure in the
// stream. With an older copy of the tag on the host, discarding the stream
// reported the stale image as the freshly pulled one.
func TestPullReportsAFailureCarriedInTheStream(t *testing.T) {
	a := pullAdapter(t, `{"status":"Pulling from library/web","id":"1.2"}
{"errorDetail":{"message":"manifest for web:1.2 not found: manifest unknown"},"error":"manifest for web:1.2 not found: manifest unknown"}
`)
	id, err := a.PullImage(context.Background(), "web:1.2", runtime.PullOptions{}, "")
	if err == nil {
		t.Fatalf("pull reported success (image %s) over a stream that says it failed", id)
	}
	if !strings.Contains(err.Error(), "manifest unknown") {
		t.Errorf("err = %v, want the engine's message", err)
	}
}

func TestPullStillSucceedsOnACleanStream(t *testing.T) {
	a := pullAdapter(t, `{"status":"Pulling from library/web","id":"1.2"}
{"status":"Digest: sha256:abc"}
{"status":"Status: Downloaded newer image for web:1.2"}
`)
	id, err := a.PullImage(context.Background(), "web:1.2", runtime.PullOptions{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if id != "sha256:stale" {
		t.Errorf("id = %q, want the inspected id", id)
	}
}

// A pull whose stream reports an error is a pull failure, never a build
// failure: the build path is echoed to the client as a 422.
func TestPullStreamErrorIsNotABuildFailure(t *testing.T) {
	a := pullAdapter(t, `{"errorDetail":{"message":"manifest unknown"},"error":"manifest unknown"}
`)
	_, err := a.PullImage(context.Background(), "example/app:v1", runtime.PullOptions{}, "")
	if err == nil {
		t.Fatal("a stream error was reported as success")
	}
	if errors.Is(err, runtime.ErrBuildFailed) {
		t.Errorf("pull error matches ErrBuildFailed: %v", err)
	}
	var bf *runtime.BuildFailedError
	if errors.As(err, &bf) {
		t.Errorf("pull error is a BuildFailedError: %v", err)
	}
	var pf *runtime.PullFailedError
	if !errors.As(err, &pf) || !strings.Contains(pf.Msg, "manifest unknown") {
		t.Errorf("want a PullFailedError carrying the registry's words, got %v", err)
	}
}

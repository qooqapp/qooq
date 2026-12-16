package docker

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/qooqapp/qooq/internal/runtime"
)

// A step that fails is the project's doing; the error must say so in a way
// internal/api can tell from a server fault, or it is masked as "internal
// error".
func TestAFailedStepIsABuildFailure(t *testing.T) {
	enc, _ := json.Marshal(map[string]any{"errorDetail": map[string]string{"message": "The command '/bin/sh -c false' returned a non-zero code: 1"}, "error": "The command '/bin/sh -c false' returned a non-zero code: 1"})
	_, err := drainBuildStream(strings.NewReader(string(enc)+"\n"), nil)
	if !errors.Is(err, runtime.ErrBuildFailed) {
		t.Fatalf("err = %v, want it to match runtime.ErrBuildFailed", err)
	}
	if !strings.Contains(err.Error(), "non-zero code: 1") {
		t.Errorf("the builder's own words were lost: %v", err)
	}
}

func TestRefusedBuildContext(t *testing.T) {
	for msg, want := range map[string]bool{
		"Error response from daemon: Cannot locate specified Dockerfile: Dockerfile":              true,
		"Error response from daemon: dockerfile parse error on line 2: unknown instruction: RUNN": true,
		"Error response from daemon: the Dockerfile (Dockerfile) cannot be empty":                 true,
		"Cannot connect to the Docker daemon at unix:///var/run/docker.sock":                      false,
		"context deadline exceeded": false,
	} {
		if got := refusedBuildContext(errors.New(msg)); got != want {
			t.Errorf("refusedBuildContext(%q) = %v, want %v", msg, got, want)
		}
	}
}

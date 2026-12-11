package core

import (
	"context"
	"errors"
	"testing"

	"github.com/qooqapp/qooq/internal/runtime"
)

// The runtime now reports a pull whose stream carried an error. Before
// create that stays a warning: the image may be local (built or loaded),
// and a genuinely missing one fails at create with its own message.
func TestDeployContinuesWhenThePullBeforeCreateFails(t *testing.T) {
	rt := newFakeRuntime()
	rt.PullImageFunc = func(ref string) (runtime.ImageID, error) {
		return "", errors.New("pull web:local: pull access denied")
	}
	s := newTestService(rt, newFakeStore())

	comp, err := s.Deploy(context.Background(), ComponentSpec{Name: "web", Image: "web:local"})
	if err != nil {
		t.Fatalf("deploy failed on a pull error: %v", err)
	}
	if comp.Status.ContainerID == "" || rt.callCount("CreateContainer") != 1 {
		t.Errorf("container not created after a failed pull (container=%q)", comp.Status.ContainerID)
	}
}

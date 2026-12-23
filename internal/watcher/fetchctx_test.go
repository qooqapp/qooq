package watcher

import (
	"context"
	"errors"
	"testing"
)

// A fetch runs under the watcher's lifetime: stopping the watcher ends a clone
// in progress instead of waiting out its timeout.
func TestAFetchEndsWithTheWatcher(t *testing.T) {
	life, stop := context.WithCancel(context.Background())
	ctx, cancel := gitAuth{parent: life}.fetchContext(&Target{Name: "web"})
	defer cancel()
	if ctx.Err() != nil {
		t.Fatal("cancelled before the watcher stopped")
	}
	if _, ok := ctx.Deadline(); !ok {
		t.Error("no timeout")
	}
	stop()
	if ctx.Err() == nil {
		t.Error("the fetch outlived the watcher")
	}

	// No lifetime given: the timeout alone bounds it.
	ctx2, cancel2 := gitAuth{}.fetchContext(&Target{Name: "web"})
	defer cancel2()
	if _, ok := ctx2.Deadline(); !ok || ctx2.Err() != nil {
		t.Error("nil parent: want a live context with a deadline")
	}
}

// The watcher's own gitAuth carries its lifetime: the wiring, not only the
// helper.
func TestTheWatchersGitAuthCarriesItsLifetime(t *testing.T) {
	life, stop := context.WithCancel(context.Background())
	defer stop()
	w := &Watcher{lifeCtx: life}
	if w.gitAuth().parent != life {
		t.Fatal("gitAuth does not carry the watcher's lifetime")
	}
}

// A fetch cut short because the watcher is stopping is not the repository's
// failure: it must not count toward giving up on it.
func TestAFetchCancelledByShutdownIsNotTheRepositorys(t *testing.T) {
	life, stop := context.WithCancel(context.Background())
	ga := gitAuth{parent: life}
	ctx, cancel := ga.fetchContext(&Target{Name: "web"})
	defer cancel()
	stop()
	err := ga.fetchErr(ctx, context.Canceled)
	if !isNotTheRepository(err) {
		t.Fatalf("%v: counted as the repository's failure", err)
	}
	if err := (gitAuth{parent: context.Background()}).fetchErr(context.Background(), errors.New("repository not found")); isNotTheRepository(err) {
		t.Fatal("an ordinary fetch failure was excused")
	}
}

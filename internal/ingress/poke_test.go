package ingress

import (
	"context"
	"testing"
	"time"
)

// A poke wakes the sync loop at once instead of at the next tick.
func TestPokeWakesTheLoopBeforeTheTick(t *testing.T) {
	m := New(nil, nil, Config{}, testManager(Config{}).log)
	m.Poke()
	done := make(chan bool, 1)
	go func() { done <- m.next(context.Background(), make(chan time.Time)) }()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("next reported the context ended")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a poke did not wake the loop")
	}
}

// Pokes that pile up while one is pending are one sync, and Poke never
// blocks the monitor's event loop that calls it.
func TestPokesCoalesceAndNeverBlock(t *testing.T) {
	m := New(nil, nil, Config{}, testManager(Config{}).log)
	for i := 0; i < 100; i++ {
		m.Poke()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	never := make(chan time.Time)
	if !m.next(ctx, never) {
		t.Fatal("the pending poke was lost")
	}
	if m.next(ctx, never) {
		t.Fatal("a hundred pokes produced more than one sync")
	}
}

package lifecycle

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

func TestTryRegister_RejectsAfterCleanupStarts(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	started := make(chan struct{})
	release := make(chan struct{})
	lifecycle.Register(func(context.Context) error { close(started); <-release; return nil })
	result := make(chan error, 1)
	go func() { result <- lifecycle.Cleanup(context.Background()) }()
	<-started
	var rejectedCalled atomic.Bool
	accepted := lifecycle.TryRegister(func(context.Context) error { rejectedCalled.Store(true); return nil })
	close(release)
	if err := <-result; err != nil {
		t.Fatalf("Cleanup() = %v; want nil", err)
	}
	if accepted || rejectedCalled.Load() {
		t.Fatalf("TryRegister() = %v, called=%v; want false, false", accepted, rejectedCalled.Load())
	}
	if lifecycle.TryRegister(nil) {
		t.Fatal("TryRegister(nil) = true; want false")
	}
}

func TestTryRegister_ConcurrentCleanup(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	var accepted, called atomic.Int32
	var callers sync.WaitGroup
	start := make(chan struct{})
	for range 64 {
		callers.Go(func() {
			<-start
			if lifecycle.TryRegister(func(context.Context) error { called.Add(1); return nil }, nil) {
				accepted.Add(1)
			}
		})
	}
	callers.Go(func() {
		<-start
		if err := lifecycle.Cleanup(context.Background()); err != nil {
			t.Errorf("Cleanup() = %v; want nil", err)
		}
	})
	close(start)
	callers.Wait()
	if got, want := called.Load(), accepted.Load(); got != want {
		t.Fatalf("called = %d; want accepted count %d", got, want)
	}
}

func TestTryRegister_PreservesHookOptions(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	var drained atomic.Bool
	lifecycle.Register(func(context.Context) error {
		if !drained.Load() {
			t.Error("cleanup ran before drain")
		}
		return nil
	})
	if !lifecycle.TryRegister(func(context.Context) error { drained.Store(true); return nil }, Drain(), Async()) {
		t.Fatal("TryRegister() = false; want true before cleanup")
	}
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup() = %v; want nil", err)
	}
}

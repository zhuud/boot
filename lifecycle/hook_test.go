package lifecycle

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHook_Call_ReturnsError(t *testing.T) {
	t.Parallel()
	want := errors.New("fail")
	hook := Hook(func(context.Context) error { return want })
	if err := hook.Call(context.Background()); !errors.Is(err, want) {
		t.Fatalf("Call error = %v; want %v", err, want)
	}
}

func TestHook_Call_RecoversPanic(t *testing.T) {
	t.Parallel()
	hook := Hook(func(context.Context) error { panic("boom") })
	err := hook.Call(context.Background())
	if err == nil || !strings.Contains(err.Error(), "hook panic: boom") {
		t.Fatalf("Call error = %v; want hook panic: boom", err)
	}
}

func TestHook_Call_NilFunc(t *testing.T) {
	t.Parallel()
	var hook Hook
	err := hook.Call(context.Background())
	if err == nil || !strings.Contains(err.Error(), "hook panic:") {
		t.Fatalf("Call error = %v; want hook panic", err)
	}
}

func TestAwait_PrefersReadyResult(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	want := errors.New("ready")
	result := make(chan error, 1)
	result <- want
	if err := await(ctx, result); !errors.Is(err, want) {
		t.Fatalf("await error = %v; want %v", err, want)
	}
}

func TestAwait_ContextDoneReturnsNil(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := await(ctx, make(chan error)); err != nil {
		t.Fatalf("await error = %v; want nil", err)
	}
}

func TestHooks_Run_InOrder(t *testing.T) {
	t.Parallel()
	var order []int
	hooks := Hooks{
		func(context.Context) error { order = append(order, 1); return nil },
		func(context.Context) error { order = append(order, 2); return nil },
		func(context.Context) error { order = append(order, 3); return nil },
	}
	if err := hooks.Run(context.Background()); err != nil {
		t.Fatalf("Run error = %v; want nil", err)
	}
	if len(order) != 3 || order[0] != 1 || order[1] != 2 || order[2] != 3 {
		t.Fatalf("order = %v; want [1 2 3]", order)
	}
}

func TestHooks_Run_JoinsErrors(t *testing.T) {
	t.Parallel()
	first, second := errors.New("first"), errors.New("second")
	hooks := Hooks{
		func(context.Context) error { return first },
		func(context.Context) error { return second },
	}
	err := hooks.Run(context.Background())
	if !errors.Is(err, first) || !errors.Is(err, second) {
		t.Fatalf("Run error = %v; want first and second", err)
	}
	if got, want := err.Error(), "first\nsecond"; got != want {
		t.Fatalf("Run error = %q; want %q", got, want)
	}
}

func TestHooks_Run_DoesNotStartAfterCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	var started atomic.Int32
	hooks := Hooks{
		func(context.Context) error {
			started.Add(1)
			cancel()
			return nil
		},
		func(context.Context) error {
			started.Add(1)
			return nil
		},
	}
	if err := hooks.Run(ctx); err != nil {
		t.Fatalf("Run error = %v; want nil", err)
	}
	if got := started.Load(); got != 1 {
		t.Fatalf("started = %d; want 1", got)
	}
}

func TestHooks_Run_DoesNotWaitForBlockedHook(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	hooks := Hooks{func(context.Context) error {
		<-release
		return errors.New("late")
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := hooks.Run(ctx)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Run elapsed %v; want to stop waiting", elapsed)
	}
	if err != nil {
		t.Fatalf("Run error = %v; want nil", err)
	}
}

func TestHooks_Run_PanicDoesNotStopLaterHook(t *testing.T) {
	t.Parallel()
	var ran atomic.Bool
	hooks := Hooks{
		func(context.Context) error { panic("boom") },
		func(context.Context) error { ran.Store(true); return nil },
	}
	err := hooks.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "hook panic: boom") {
		t.Fatalf("Run error = %v; want hook panic: boom", err)
	}
	if !ran.Load() {
		t.Fatal("later hook did not run")
	}
}

func TestHooks_RunLIFO(t *testing.T) {
	t.Parallel()
	var order []int
	hooks := Hooks{
		func(context.Context) error { order = append(order, 1); return nil },
		func(context.Context) error { order = append(order, 2); return nil },
		func(context.Context) error { order = append(order, 3); return nil },
	}
	if err := hooks.RunLIFO(context.Background()); err != nil {
		t.Fatalf("RunLIFO error = %v; want nil", err)
	}
	if len(order) != 3 || order[0] != 3 || order[1] != 2 || order[2] != 1 {
		t.Fatalf("order = %v; want [3 2 1]", order)
	}
}

func TestHooks_RunAsync_StartsBeforeWait(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var closeOnce sync.Once
	closeRelease := func() { closeOnce.Do(func() { close(release) }) }
	t.Cleanup(closeRelease)
	started := make(chan struct{}, 2)
	hooks := Hooks{
		func(context.Context) error { started <- struct{}{}; <-release; return nil },
		func(context.Context) error { started <- struct{}{}; <-release; return nil },
	}
	wait := hooks.RunAsync(context.Background())
	for i := range 2 {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatalf("started = %d; want 2 before wait", i)
		}
	}
	closeRelease()
	if err := wait(context.Background()); err != nil {
		t.Fatalf("wait error = %v; want nil", err)
	}
}

func TestHooks_RunAsync_JoinsErrors(t *testing.T) {
	t.Parallel()
	first, second := errors.New("first"), errors.New("second")
	hooks := Hooks{
		func(context.Context) error { return first },
		func(context.Context) error { return second },
	}
	err := hooks.RunAsync(context.Background())(context.Background())
	if !errors.Is(err, first) || !errors.Is(err, second) {
		t.Fatalf("wait error = %v; want first and second", err)
	}
}

func TestHooks_RunAsync_Empty(t *testing.T) {
	t.Parallel()
	if err := Hooks(nil).RunAsync(context.Background())(context.Background()); err != nil {
		t.Fatalf("wait error = %v; want nil", err)
	}
}

func TestHooks_RunAsync_DoesNotWait(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var closeOnce sync.Once
	closeRelease := func() { closeOnce.Do(func() { close(release) }) }
	t.Cleanup(closeRelease)
	finished := make(chan struct{})
	hooks := Hooks{func(context.Context) error {
		<-release
		close(finished)
		return errors.New("late")
	}}
	wait := hooks.RunAsync(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	err := wait(ctx)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("wait elapsed %v; want to stop waiting", elapsed)
	}
	if err != nil {
		t.Fatalf("wait error = %v; want nil", err)
	}
	closeRelease()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("abandoned hook did not finish")
	}
}

func TestHooks_Run_CanBeRegisteredAsHook(t *testing.T) {
	t.Parallel()
	var order []string
	inner := Hooks{func(context.Context) error { order = append(order, "inner"); return nil }}
	lifecycle := New(WithPhaseDelay(0))
	lifecycle.Register(inner.Run)
	lifecycle.Register(func(context.Context) error { order = append(order, "outer"); return nil })
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	if len(order) != 2 || order[0] != "outer" || order[1] != "inner" {
		t.Fatalf("order = %v; want [outer inner]", order)
	}
}

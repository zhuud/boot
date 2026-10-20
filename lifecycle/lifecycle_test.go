package lifecycle

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func noop(context.Context) error { return nil }

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

// useFreshBootstrap 把进程级 Default 和占位实例换成新的 Lifecycle，避免用例互相污染。
// SetDefault 只在被替换的实例就是 bootstrap 时迁移，所以两者必须一起换。
func useFreshBootstrap(t *testing.T) *Lifecycle {
	t.Helper()
	defaultMu.Lock()
	previousDefault := defaultLifecycle
	previousBootstrap := bootstrap
	fresh := New()
	bootstrap = fresh
	defaultLifecycle = fresh
	defaultMu.Unlock()
	t.Cleanup(func() {
		defaultMu.Lock()
		defaultLifecycle = previousDefault
		bootstrap = previousBootstrap
		defaultMu.Unlock()
	})
	return fresh
}

func TestNew(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		options        []Option
		wantTimeout    time.Duration
		wantPhaseDelay time.Duration
	}{
		{name: "defaults", wantTimeout: DefaultTimeout, wantPhaseDelay: defaultPhaseDelay},
		{name: "nil option", options: []Option{nil}, wantTimeout: DefaultTimeout, wantPhaseDelay: defaultPhaseDelay},
		{name: "timeout", options: []Option{WithTimeout(time.Second)}, wantTimeout: time.Second, wantPhaseDelay: defaultPhaseDelay},
		{name: "last timeout wins", options: []Option{WithTimeout(time.Second), WithTimeout(2 * time.Second)}, wantTimeout: 2 * time.Second, wantPhaseDelay: defaultPhaseDelay},
		{name: "non-positive timeout ignored", options: []Option{WithTimeout(time.Second), WithTimeout(0), WithTimeout(-time.Second)}, wantTimeout: time.Second, wantPhaseDelay: defaultPhaseDelay},
		{name: "phase delay", options: []Option{WithPhaseDelay(time.Second)}, wantTimeout: DefaultTimeout, wantPhaseDelay: time.Second},
		{name: "phase delay disabled", options: []Option{WithPhaseDelay(time.Second), WithPhaseDelay(0)}, wantTimeout: DefaultTimeout, wantPhaseDelay: 0},
		{name: "negative phase delay", options: []Option{WithPhaseDelay(-time.Second)}, wantTimeout: DefaultTimeout, wantPhaseDelay: -time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			lifecycle := New(tt.options...)
			if lifecycle.timeout != tt.wantTimeout {
				t.Fatalf("timeout = %v; want %v", lifecycle.timeout, tt.wantTimeout)
			}
			if lifecycle.phaseDelay != tt.wantPhaseDelay {
				t.Fatalf("phaseDelay = %v; want %v", lifecycle.phaseDelay, tt.wantPhaseDelay)
			}
		})
	}
}

func TestHookOptions(t *testing.T) {
	t.Parallel()
	registration := hookOptions{phase: phaseCleanup}
	Drain()(&registration)
	if registration.phase != phaseDrain {
		t.Fatalf("phase = %v; want phaseDrain", registration.phase)
	}
	Async()(&registration)
	if !registration.async {
		t.Fatalf("async = %v; want true", registration.async)
	}
}

func TestZeroValueCleanupPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("Cleanup did not panic; want unusable zero value")
		}
	}()
	var lifecycle Lifecycle
	_ = lifecycle.Cleanup(context.Background())
}

func TestRegister_IgnoresNil(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	var ran atomic.Bool
	lifecycle.Register(nil)
	lifecycle.RegisterCloser(nil)
	lifecycle.Register(func(context.Context) error { ran.Store(true); return nil }, nil)
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	if !ran.Load() {
		t.Fatal("hook did not run")
	}
}

func TestCleanup_SyncLIFO(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	var order []int
	lifecycle.Register(func(context.Context) error { order = append(order, 1); return nil })
	lifecycle.Register(func(context.Context) error { order = append(order, 2); return nil })
	lifecycle.Register(func(context.Context) error { order = append(order, 3); return nil })
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	if len(order) != 3 || order[0] != 3 || order[1] != 2 || order[2] != 1 {
		t.Fatalf("order = %v; want [3 2 1]", order)
	}
}

func TestCleanup_DrainBeforeCleanup(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	var mu sync.Mutex
	var order []string
	record := func(name string) Hook {
		return func(context.Context) error {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			return nil
		}
	}
	lifecycle.Register(record("drain-1"), Drain())
	lifecycle.Register(record("drain-2"), Drain())
	lifecycle.Register(record("cleanup-1"))
	lifecycle.Register(record("cleanup-async"), Async())
	lifecycle.Register(record("cleanup-2"))
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 5 || order[0] != "drain-2" || order[1] != "drain-1" {
		t.Fatalf("order = %v; want drain prefix [drain-2 drain-1 ...]", order)
	}
	serialIndex := map[string]int{}
	for i, name := range order[2:] {
		serialIndex[name] = i
	}
	if serialIndex["cleanup-2"] > serialIndex["cleanup-1"] {
		t.Fatalf("order = %v; want cleanup-2 before cleanup-1", order)
	}
	if _, ok := serialIndex["cleanup-async"]; !ok {
		t.Fatalf("order = %v; want cleanup-async", order)
	}
}

func TestCleanup_AsyncStartsWhileSerialRuns(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	var finished atomic.Int32
	lifecycle.Register(func(context.Context) error {
		started <- struct{}{}
		<-release
		finished.Add(1)
		return nil
	}, Async())
	lifecycle.Register(func(context.Context) error {
		started <- struct{}{}
		<-release
		finished.Add(1)
		return nil
	}, Async())
	lifecycle.Register(func(context.Context) error {
		for range 2 {
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("async hook did not start before serial hook returned")
			}
		}
		close(release)
		return nil
	})
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	if got := finished.Load(); got != 2 {
		t.Fatalf("finished = %d; want 2", got)
	}
}

func TestCleanup_EmptyPhaseSkipsDelay(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(2 * time.Second))
	lifecycle.Register(noop)
	start := time.Now()
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("Cleanup elapsed %v; want empty phase to skip delay", elapsed)
	}
}

func TestCleanup_NilContext(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithTimeout(time.Second), WithPhaseDelay(0))
	var hasDeadline bool
	lifecycle.Register(func(ctx context.Context) error {
		_, hasDeadline = ctx.Deadline()
		return nil
	})
	if err := lifecycle.Cleanup(nil); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	if !hasDeadline {
		t.Fatal("hook ctx has no deadline")
	}
}

func TestCleanup_HookDeadlineFromTimeout(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithTimeout(time.Second), WithPhaseDelay(0))
	var remain time.Duration
	start := time.Now()
	lifecycle.Register(func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("hook ctx has no deadline")
		}
		remain = deadline.Sub(start)
		return nil
	})
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	if remain <= 0 || remain > time.Second+200*time.Millisecond {
		t.Fatalf("deadline in %v; want about 1s", remain)
	}
}

func TestCleanup_CallerDeadlineWins(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithTimeout(5*time.Second), WithPhaseDelay(0))
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	var remain time.Duration
	start := time.Now()
	lifecycle.Register(func(hookCtx context.Context) error {
		deadline, ok := hookCtx.Deadline()
		if !ok {
			t.Fatal("hook ctx has no deadline")
		}
		remain = deadline.Sub(start)
		return nil
	})
	if err := lifecycle.Cleanup(ctx); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	if remain > 2*time.Second {
		t.Fatalf("deadline in %v; want caller deadline", remain)
	}
}

func TestCleanup_Idempotent(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	want := errors.New("cleanup failed")
	var runs atomic.Int32
	lifecycle.Register(func(context.Context) error { runs.Add(1); return nil }, Drain())
	lifecycle.Register(func(context.Context) error { runs.Add(1); return want })
	lifecycle.Register(func(context.Context) error { runs.Add(1); return nil }, Async())
	first := lifecycle.Cleanup(context.Background())
	second := lifecycle.Cleanup(context.Background())
	if !errors.Is(first, want) || !errors.Is(second, want) {
		t.Fatalf("Cleanup error = %v then %v; want %v", first, second, want)
	}
	if got := runs.Load(); got != 3 {
		t.Fatalf("runs = %d; want 3", got)
	}
}

func TestCleanup_ConcurrentCallsRunHooksOnce(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	want := errors.New("cleanup failed")
	release := make(chan struct{})
	started := make(chan struct{})
	var runs atomic.Int32
	var startOnce sync.Once
	lifecycle.Register(func(context.Context) error {
		if runs.Add(1) == 1 {
			startOnce.Do(func() { close(started) })
		}
		<-release
		return want
	})

	const callers = 10
	errc := make(chan error, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errc <- lifecycle.Cleanup(context.Background())
		}()
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("hook did not start")
	}
	close(release)
	wg.Wait()
	if got := runs.Load(); got != 1 {
		t.Fatalf("runs = %d; want 1", got)
	}
	for range callers {
		if err := <-errc; !errors.Is(err, want) {
			t.Fatalf("Cleanup error = %v; want %v", err, want)
		}
	}
}

func TestRegister_ConcurrentWithCleanupDoesNotLoseHooks(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	const count = 64
	finished := make(chan struct{}, count)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			lifecycle.Register(func(context.Context) error {
				finished <- struct{}{}
				return nil
			})
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		if err := lifecycle.Cleanup(context.Background()); err != nil {
			t.Errorf("Cleanup error = %v; want nil", err)
		}
	}()
	close(start)
	wg.Wait()

	timeout := time.After(2 * time.Second)
	for i := range count {
		select {
		case <-finished:
		case <-timeout:
			t.Fatalf("finished = %d; want %d", i, count)
		}
	}
}

func TestRegister_AfterCleanupUsesBackground(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}

	got := make(chan context.Context, 1)
	late := errors.New("late")
	lifecycle.Register(func(hookCtx context.Context) error {
		got <- hookCtx
		return late
	})
	select {
	case hookCtx := <-got:
		if hookCtx.Done() != nil {
			t.Fatal("late hook ctx is cancelable; want Background")
		}
		if _, ok := hookCtx.Deadline(); ok {
			t.Fatal("late hook ctx has deadline; want Background")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("late hook did not run")
	}
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want late hook error discarded", err)
	}
}

func TestRegisterCloser(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	want := errors.New("close")
	var closed atomic.Bool
	lifecycle.RegisterCloser(closerFunc(func() error { closed.Store(true); return want }))
	lifecycle.RegisterCloser(closerFunc(func() error { return nil }), Async())
	err := lifecycle.Cleanup(context.Background())
	if !errors.Is(err, want) {
		t.Fatalf("Cleanup error = %v; want %v", err, want)
	}
	if !closed.Load() {
		t.Fatal("closer did not run")
	}
}

func TestCleanup_JoinsErrorsAndPanic(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	first, second := errors.New("first"), errors.New("second")
	var ran atomic.Bool
	lifecycle.Register(func(context.Context) error { ran.Store(true); return first })
	lifecycle.Register(func(context.Context) error { panic("boom") })
	lifecycle.Register(func(context.Context) error { return second }, Async())
	err := lifecycle.Cleanup(context.Background())
	if !errors.Is(err, first) || !errors.Is(err, second) {
		t.Fatalf("Cleanup error = %v; want first and second", err)
	}
	if !strings.Contains(err.Error(), "hook panic: boom") {
		t.Fatalf("Cleanup error = %v; want hook panic: boom", err)
	}
	if !ran.Load() {
		t.Fatal("hook after panic did not run")
	}
}

func TestDone(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(0))
	if lifecycle.Done() != lifecycle.Done() {
		t.Fatal("Done() returned different channels")
	}
	select {
	case <-lifecycle.Done():
		t.Fatal("Done closed before Cleanup")
	default:
	}
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	select {
	case <-lifecycle.Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed after Cleanup")
	}
}

func TestInstancesAreIndependent(t *testing.T) {
	t.Parallel()
	first := New(WithPhaseDelay(0))
	second := New(WithPhaseDelay(0))
	var firstRuns, secondRuns atomic.Int32
	first.Register(func(context.Context) error { firstRuns.Add(1); return nil })
	second.Register(func(context.Context) error { secondRuns.Add(1); return nil })
	if err := first.Cleanup(context.Background()); err != nil {
		t.Fatalf("first Cleanup error = %v; want nil", err)
	}
	select {
	case <-second.Done():
		t.Fatal("second Done closed by first Cleanup")
	default:
	}
	if got := firstRuns.Load(); got != 1 {
		t.Fatalf("first runs = %d; want 1", got)
	}
	if got := secondRuns.Load(); got != 0 {
		t.Fatalf("second runs = %d; want 0", got)
	}
	if err := second.Cleanup(context.Background()); err != nil {
		t.Fatalf("second Cleanup error = %v; want nil", err)
	}
	if got := secondRuns.Load(); got != 1 {
		t.Fatalf("second runs = %d; want 1", got)
	}
}

func TestPhaseDelay_BetweenNonEmptyPhases(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(100 * time.Millisecond))
	lifecycle.Register(noop, Drain())
	lifecycle.Register(noop)
	start := time.Now()
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	if elapsed := time.Since(start); elapsed < 70*time.Millisecond {
		t.Fatalf("Cleanup elapsed %v; want phase delay", elapsed)
	}
}

func TestPhaseDelay_NonPositiveDisablesDelay(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		delay time.Duration
	}{
		{name: "zero", delay: 0},
		{name: "negative", delay: -time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			lifecycle := New(WithPhaseDelay(tt.delay))
			lifecycle.Register(noop, Drain())
			lifecycle.Register(noop)
			start := time.Now()
			if err := lifecycle.Cleanup(context.Background()); err != nil {
				t.Fatalf("Cleanup(%v) error = %v; want nil", tt.delay, err)
			}
			if elapsed := time.Since(start); elapsed >= time.Second {
				t.Fatalf("Cleanup(%v) elapsed %v; want delay disabled", tt.delay, elapsed)
			}
		})
	}
}

func TestPhaseDelay_SkippedWhenContextDone(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithTimeout(40*time.Millisecond), WithPhaseDelay(5*time.Second))
	lifecycle.Register(noop, Drain())
	var ran atomic.Bool
	lifecycle.Register(func(context.Context) error { ran.Store(true); return nil })
	start := time.Now()
	err := lifecycle.Cleanup(context.Background())
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("Cleanup elapsed %v; want phase delay skipped", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Cleanup error = %v; want DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "lifecycle cleanup abandoned:") {
		t.Fatalf("Cleanup error = %v; want abandoned", err)
	}
	if ran.Load() {
		t.Fatal("cleanup hook ran after timeout during phase delay")
	}
}

func TestCleanup_AlreadyCanceledContext(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithPhaseDelay(5 * time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	asyncStarted := make(chan struct{})
	var serialRan atomic.Bool
	lifecycle.Register(func(context.Context) error { serialRan.Store(true); return nil }, Drain())
	lifecycle.Register(func(context.Context) error {
		close(asyncStarted)
		return nil
	}, Drain(), Async())
	var laterRan atomic.Bool
	lifecycle.Register(func(context.Context) error { laterRan.Store(true); return nil })

	start := time.Now()
	err := lifecycle.Cleanup(ctx)
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("Cleanup elapsed %v; want immediate abandon", elapsed)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Cleanup error = %v; want Canceled", err)
	}
	if serialRan.Load() || laterRan.Load() {
		t.Fatal("serial hook ran on an already canceled context")
	}
	select {
	case <-asyncStarted:
	case <-time.After(time.Second):
		t.Fatal("async hook did not start")
	}
	select {
	case <-lifecycle.Done():
	default:
		t.Fatal("Done not closed")
	}
}

func TestCleanup_AbandonsBlockedHook(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithTimeout(30*time.Millisecond), WithPhaseDelay(0))
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	late := errors.New("late")
	lifecycle.Register(func(context.Context) error {
		<-release
		return late
	})
	start := time.Now()
	err := lifecycle.Cleanup(context.Background())
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Cleanup elapsed %v; want abandon near timeout", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Cleanup error = %v; want DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "lifecycle cleanup abandoned:") {
		t.Fatalf("Cleanup error = %v; want abandoned", err)
	}
	if errors.Is(err, late) {
		t.Fatalf("Cleanup error = %v; want abandoned hook error discarded", err)
	}
	select {
	case <-lifecycle.Done():
	default:
		t.Fatal("Done not closed")
	}
}

func TestCleanup_AbandonedStopsLaterHooks(t *testing.T) {
	t.Parallel()
	lifecycle := New(WithTimeout(40*time.Millisecond), WithPhaseDelay(0))
	want := errors.New("closed")
	var laterSerial, laterPhase atomic.Bool
	lifecycle.Register(func(context.Context) error { laterSerial.Store(true); return nil }, Drain())
	lifecycle.Register(func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	}, Drain())
	lifecycle.Register(func(context.Context) error { return want }, Drain())
	lifecycle.Register(func(context.Context) error { laterPhase.Store(true); return nil })

	err := lifecycle.Cleanup(context.Background())
	if !errors.Is(err, want) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Cleanup error = %v; want %v and DeadlineExceeded", err, want)
	}
	if !strings.Contains(err.Error(), "lifecycle cleanup abandoned:") {
		t.Fatalf("Cleanup error = %v; want abandoned", err)
	}
	time.Sleep(30 * time.Millisecond)
	if laterSerial.Load() || laterPhase.Load() {
		t.Fatalf("laterSerial = %v, laterPhase = %v; want both false", laterSerial.Load(), laterPhase.Load())
	}
}

func TestDefaultSignals(t *testing.T) {
	t.Parallel()
	want := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	if len(DefaultSignals) != len(want) {
		t.Fatalf("DefaultSignals = %v; want %v", DefaultSignals, want)
	}
	for i, signal := range want {
		if DefaultSignals[i] != signal {
			t.Fatalf("DefaultSignals = %v; want %v", DefaultSignals, want)
		}
	}
}

func TestWait_ReturnsWhenCleanupFinishes(t *testing.T) {
	lifecycle := New(WithPhaseDelay(0))
	want := errors.New("bye")
	var runs atomic.Int32
	lifecycle.Register(func(context.Context) error {
		runs.Add(1)
		return want
	})
	first := make(chan error, 1)
	second := make(chan error, 1)
	go func() { first <- lifecycle.Wait(os.Interrupt) }()
	go func() { second <- lifecycle.Wait(os.Interrupt) }()
	if err := lifecycle.Cleanup(context.Background()); !errors.Is(err, want) {
		t.Fatalf("Cleanup error = %v; want %v", err, want)
	}
	for _, result := range []<-chan error{first, second} {
		select {
		case err := <-result:
			if !errors.Is(err, want) {
				t.Fatalf("Wait error = %v; want %v", err, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Wait did not return")
		}
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("runs = %d; want 1", got)
	}
}

func TestPackageAPI_DelegatesToDefault(t *testing.T) {
	lifecycle := useFreshBootstrap(t)
	if Default() != lifecycle {
		t.Fatalf("Default() = %p; want %p", Default(), lifecycle)
	}
	var closed atomic.Bool
	RegisterCloser(closerFunc(func() error { closed.Store(true); return nil }))
	select {
	case <-Done():
		t.Fatal("Done closed before Cleanup")
	default:
	}
	if err := Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	if !closed.Load() {
		t.Fatal("closer did not run on Default")
	}
	select {
	case <-Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed")
	}
}

func TestSetDefault_NilIgnored(t *testing.T) {
	current := useFreshBootstrap(t)
	SetDefault(nil)
	if Default() != current {
		t.Fatal("SetDefault(nil) replaced Default")
	}
}

func TestSetDefault_AdoptsBootstrapRegistrations(t *testing.T) {
	placeholder := useFreshBootstrap(t)
	var mu sync.Mutex
	var order []string
	record := func(name string) Hook {
		return func(context.Context) error {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			return nil
		}
	}
	Register(record("bootstrap-a"))
	Register(record("bootstrap-b"))
	Register(record("bootstrap-drain"), Drain())

	lifecycle := New(WithPhaseDelay(0))
	lifecycle.Register(record("own"))
	SetDefault(lifecycle)

	placeholder.mu.Lock()
	leftover := 0
	for _, hooks := range placeholder.registered {
		leftover += len(hooks.serial) + len(hooks.parallel)
	}
	placeholder.mu.Unlock()
	if leftover != 0 {
		t.Fatalf("bootstrap hooks = %d; want 0", leftover)
	}
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"bootstrap-drain", "bootstrap-b", "bootstrap-a", "own"}
	if len(order) != len(want) {
		t.Fatalf("order = %v; want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v; want %v", order, want)
		}
	}
}

func TestSetDefault_AdoptsAsyncHooks(t *testing.T) {
	useFreshBootstrap(t)
	asyncStarted := make(chan struct{})
	serialStarted := make(chan struct{})
	Register(func(context.Context) error {
		close(asyncStarted)
		<-serialStarted
		return nil
	}, Async())

	lifecycle := New(WithTimeout(2*time.Second), WithPhaseDelay(0))
	lifecycle.Register(func(context.Context) error {
		<-asyncStarted
		close(serialStarted)
		return nil
	})
	SetDefault(lifecycle)
	if err := lifecycle.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
}

func TestSetDefault_DoesNotAdoptOwned(t *testing.T) {
	useFreshBootstrap(t)
	first := New(WithPhaseDelay(0))
	SetDefault(first)
	var ran atomic.Bool
	first.Register(func(context.Context) error { ran.Store(true); return nil })

	second := New(WithPhaseDelay(0))
	SetDefault(second)
	if err := second.Cleanup(context.Background()); err != nil {
		t.Fatalf("second Cleanup error = %v; want nil", err)
	}
	if ran.Load() {
		t.Fatal("owned hook migrated to the replacement")
	}
	if err := first.Cleanup(context.Background()); err != nil {
		t.Fatalf("first Cleanup error = %v; want nil", err)
	}
	if !ran.Load() {
		t.Fatal("owned hook did not stay on the original lifecycle")
	}
}

func TestSetDefault_SameBootstrapKeepsHooks(t *testing.T) {
	placeholder := useFreshBootstrap(t)
	var ran atomic.Bool
	Register(func(context.Context) error { ran.Store(true); return nil })
	SetDefault(placeholder)
	if err := Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup error = %v; want nil", err)
	}
	if !ran.Load() {
		t.Fatal("hook did not run")
	}
}

func TestSetDefault_StoppingBootstrapIsNotAdopted(t *testing.T) {
	useFreshBootstrap(t)
	release := make(chan struct{})
	errc := make(chan error, 1)
	t.Cleanup(func() {
		close(release)
		select {
		case err := <-errc:
			if err != nil {
				t.Errorf("bootstrap Cleanup error = %v; want nil", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("bootstrap Cleanup did not return")
		}
	})

	started := make(chan struct{})
	var runs atomic.Int32
	Register(func(context.Context) error {
		runs.Add(1)
		close(started)
		<-release
		return nil
	})
	go func() { errc <- Cleanup(context.Background()) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("bootstrap hook did not start")
	}

	next := New(WithPhaseDelay(0))
	var nextRan atomic.Bool
	next.Register(func(context.Context) error { nextRan.Store(true); return nil })
	SetDefault(next)
	if err := next.Cleanup(context.Background()); err != nil {
		t.Fatalf("next Cleanup error = %v; want nil", err)
	}
	if !nextRan.Load() {
		t.Fatal("replacement hook did not run")
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("bootstrap runs = %d; want 1", got)
	}
}

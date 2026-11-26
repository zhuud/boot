package lifecycle_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zhuud/boot/lifecycle"
)

// Example 演示先摘流，再按注册逆序释放依赖。
func Example() {
	owner := lifecycle.New(lifecycle.WithPhaseDelay(0))
	for _, name := range []string{"database", "worker", "listener"} {
		var options []lifecycle.HookOption
		if name == "listener" {
			options = append(options, lifecycle.Drain())
		}
		owner.Register(func(context.Context) error { fmt.Println(name); return nil }, options...)
	}
	fmt.Println(owner.Cleanup(context.Background()))
	// Output:
	// listener
	// worker
	// database
	// <nil>
}

// TestNewDefaults 验证默认实例的预算、阶段间隔和完成通知。
func TestNewDefaults(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner := lifecycle.New()
		done := owner.Done()
		if done == nil || owner.Done() != done {
			t.Fatal("Done before cleanup is nil or unstable; want one stable channel")
		}
		select {
		case <-done:
			t.Fatal("Done before cleanup is closed; want open")
		default:
		}
		start := time.Now()
		var deadline time.Time
		if !owner.TryRegister(func(ctx context.Context) error { deadline, _ = ctx.Deadline(); return nil }, lifecycle.Drain()) {
			t.Fatal("TryRegister before cleanup = false; want true")
		}
		owner.Register(nil)
		if err := owner.Cleanup(t.Context()); err != nil || deadline.Sub(start) != lifecycle.DefaultTimeout || time.Since(start) != 2500*time.Millisecond {
			t.Fatalf("cleanup=%v budget=%v elapsed=%v; want nil, %v, 2.5s", err, deadline.Sub(start), time.Since(start), lifecycle.DefaultTimeout)
		}
		select {
		case <-done:
		default:
			t.Fatal("Done after cleanup is open; want closed")
		}
	})
}

// TestPhaseBarrier 验证同阶段异步与串行可重叠，下一阶段等待两者且继续收集错误。
func TestPhaseBarrier(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner := lifecycle.New(nil, lifecycle.WithPhaseDelay(0))
		started, release := make(chan struct{}), make(chan struct{})
		var calls []string
		first, second := errors.New("drain"), errors.New("cleanup")
		owner.Register(func(context.Context) error { close(started); <-release; return first }, lifecycle.Drain(), lifecycle.Async())
		owner.Register(func(context.Context) error { <-started; calls = append(calls, "serial"); return nil }, lifecycle.Drain())
		owner.Register(func(context.Context) error { calls = append(calls, "cleanup"); return second }, nil)
		result := make(chan error, 1)
		go func() { result <- owner.Cleanup(t.Context()) }()
		synctest.Wait()
		before := slices.Clone(calls)
		close(release)
		err := <-result
		if !slices.Equal(before, []string{"serial"}) || !slices.Equal(calls, []string{"serial", "cleanup"}) || !errors.Is(err, first) || !errors.Is(err, second) {
			t.Fatalf("before=%v after=%v err=%v; want [serial], [serial cleanup], both errors", before, calls, err)
		}
	})
}

// TestCleanupDeadline 检查阻塞钩子不阻碍协调器按较早期限结束，迟到注册独立运行。
func TestCleanupDeadline(t *testing.T) {
	tests := []struct {
		name           string
		parent, budget time.Duration
	}{{"parent", time.Second, time.Hour}, {"owner", time.Hour, time.Second}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				owner := lifecycle.New(lifecycle.WithTimeout(tt.budget), lifecycle.WithTimeout(0))
				ctx, cancel := context.WithTimeout(t.Context(), tt.parent)
				defer cancel()
				release := make(chan struct{})
				defer close(release)
				started := make(chan struct{})
				var calls atomic.Int32
				owner.Register(func(context.Context) error { t.Error("unexpected serial hook after deadline"); return nil })
				owner.Register(func(context.Context) error { calls.Add(1); close(started); <-release; return nil })
				start := time.Now()
				results := make(chan error, 2)
				go func() { results <- owner.Cleanup(ctx) }()
				<-started
				if owner.TryRegister(nil) {
					t.Fatal("TryRegister after freeze = true; want false")
				}
				late := make(chan error, 1)
				owner.Register(func(ctx context.Context) error { late <- ctx.Err(); return nil })
				if err := <-late; err != nil {
					t.Fatalf("late context = %v; want nil", err)
				}
				// 先让虚拟时钟推进到截止点，再检查重复调用返回同一结果。
				time.Sleep(time.Second)
				synctest.Wait()
				go func() { results <- owner.Cleanup(t.Context()) }()
				for range 2 {
					if err := <-results; !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("Cleanup() = %v; want deadline", err)
					}
				}
				select {
				case <-owner.Done():
				default:
					t.Fatal("Done open after Cleanup; want closed")
				}
				if elapsed := time.Since(start); elapsed != time.Second || calls.Load() != 1 {
					t.Fatalf("elapsed=%v calls=%d; want 1s, 1", elapsed, calls.Load())
				}
			})
		})
	}
}

// TestCleanupCollectsReadyParallelError 验证串行等待被取消时仍收集并行错误，迟到结果不改写清理结果。
func TestCleanupCollectsReadyParallelError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner := lifecycle.New()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		readyErr, lateErr := errors.New("parallel failed"), errors.New("serial failed late")
		release := make(chan struct{})
		owner.Register(func(context.Context) error { return readyErr }, lifecycle.Async())
		owner.Register(func(context.Context) error { <-release; return lateErr })
		result := make(chan error, 1)
		go func() { result <- owner.Cleanup(ctx) }()
		synctest.Wait()
		cancel()
		err := <-result
		close(release)
		synctest.Wait()
		if !errors.Is(err, context.Canceled) || !errors.Is(err, readyErr) || errors.Is(err, lateErr) {
			t.Fatalf("Cleanup() = %v; want cancellation and parallel failure only", err)
		}
		if again := owner.Cleanup(t.Context()); again != err {
			t.Fatalf("second Cleanup() = %v; want cached result %v", again, err)
		}
	})
}

// TestCleanupAlreadyCanceled 验证空队列无需清理，非空队列则报告取消且不启动钩子。
func TestCleanupAlreadyCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	owner := lifecycle.New()
	if err := owner.Cleanup(ctx); err != nil {
		t.Fatalf("empty Cleanup = %v; want nil", err)
	}
	owner = lifecycle.New()
	hook := func(context.Context) error { t.Error("unexpected hook after cancellation"); return nil }
	owner.Register(hook)
	owner.Register(hook, lifecycle.Async())
	if err := owner.Cleanup(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Cleanup = %v; want canceled", err)
	}
}

// TestHookCancellationIsLocal 验证单个钩子的取消错误不会阻止未取消的后续阶段。
func TestHookCancellationIsLocal(t *testing.T) {
	owner := lifecycle.New(lifecycle.WithPhaseDelay(0))
	owner.Register(func(context.Context) error { return context.Canceled }, lifecycle.Drain(), lifecycle.Async())
	var released bool
	owner.Register(func(context.Context) error { released = true; return nil })
	err := owner.Cleanup(t.Context())
	if !errors.Is(err, context.Canceled) || !released {
		t.Fatalf("Cleanup() = %v, released = %t; want hook cancellation and resource released", err, released)
	}
}

// TestPhaseDelayCancellation 检查阶段间取消后，下一阶段的串行和异步钩子均不启动。
func TestPhaseDelayCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner := lifecycle.New()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		drained := make(chan struct{})
		drainErr := errors.New("drain failed")
		owner.Register(func(context.Context) error { close(drained); return drainErr }, lifecycle.Drain())
		owner.Register(func(context.Context) error { t.Error("unexpected serial hook"); return nil })
		owner.Register(func(context.Context) error { t.Error("unexpected async hook"); return nil }, lifecycle.Async())
		result := make(chan error, 1)
		go func() { result <- owner.Cleanup(ctx) }()
		<-drained
		synctest.Wait()
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) || !errors.Is(err, drainErr) {
			t.Fatalf("Cleanup() = %v; want cancellation and drain error", err)
		}
	})
}

// TestConcurrentCleanup 验证后续调用即使已取消，也等待首次清理并共享其结果。
func TestConcurrentCleanup(t *testing.T) {
	owner := lifecycle.New()
	started, release := make(chan struct{}), make(chan struct{})
	failure := errors.New("close failed")
	var calls atomic.Int32
	owner.Register(func(context.Context) error {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return failure
	})
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- owner.Cleanup(t.Context()) }()
	<-started
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	entered := make(chan struct{})
	go func() {
		close(entered)
		second <- owner.Cleanup(ctx)
	}()
	<-entered
	close(release)
	got, again := <-first, <-second
	if !errors.Is(got, failure) || again != got || calls.Load() != 1 {
		t.Fatalf("Cleanup = (%v, %v), calls = %d; want same failure and one call", got, again, calls.Load())
	}
}

// TestRegisterDuringFreeze 验证竞争注册时每个成功入队的钩子恰好执行一次，被拒绝的钩子不执行。
func TestRegisterDuringFreeze(t *testing.T) {
	owner := lifecycle.New()
	const count = 32
	var calls [count]atomic.Int32
	var accepted [count]bool
	start := make(chan struct{})
	registered := make(chan int, count)
	for i := range count {
		go func() {
			<-start
			accepted[i] = owner.TryRegister(func(context.Context) error { calls[i].Add(1); return nil })
			registered <- i
		}()
	}
	cleaned := make(chan error, 1)
	go func() { <-start; cleaned <- owner.Cleanup(t.Context()) }()
	close(start)
	if err := <-cleaned; err != nil {
		t.Fatalf("Cleanup = %v; want nil", err)
	}
	for range count {
		i := <-registered
		var want int32
		if accepted[i] {
			want = 1
		}
		if got := calls[i].Load(); got != want {
			t.Errorf("hook %d: accepted=%t calls=%d; want %d", i, accepted[i], got, want)
		}
	}
}

type closerFunc func() error

// Close 执行测试资源的释放操作。
func (f closerFunc) Close() error { return f() }

// TestDefaultOwnership 验证启动期接管和后续切换不改绑旧指针或完成通知。
func TestDefaultOwnership(t *testing.T) {
	bootstrap := lifecycle.Default()
	t.Cleanup(func() { lifecycle.SetDefault(bootstrap) })
	owner := lifecycle.New(lifecycle.WithPhaseDelay(0), lifecycle.WithTimeout(time.Second))
	parallelStarted, serialStarted := make(chan struct{}), make(chan struct{})
	lifecycle.Register(func(ctx context.Context) error {
		close(parallelStarted)
		select {
		case <-serialStarted:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, lifecycle.Drain(), lifecycle.Async())
	lifecycle.Register(func(ctx context.Context) error {
		select {
		case <-parallelStarted:
			close(serialStarted)
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, lifecycle.Drain())
	var closes int
	lifecycle.RegisterCloser(nil)
	lifecycle.RegisterCloser(closerFunc(func() error {
		closes++
		select {
		case <-serialStarted:
			return nil
		default:
			return errors.New("resource closed before drain")
		}
	}))
	lifecycle.SetDefault(owner)
	done := lifecycle.Done()
	lifecycle.SetDefault(nil)
	if lifecycle.Default() != owner {
		t.Fatal("Default after nil replacement changed; want owner")
	}
	next := lifecycle.New()
	lifecycle.SetDefault(next)
	if err := lifecycle.Cleanup(t.Context()); err != nil || closes != 0 {
		t.Fatalf("next cleanup=%v closes=%d; want nil, 0", err, closes)
	}
	select {
	case <-done:
		t.Fatal("owner Done closed by replacement; want open")
	default:
	}
	if err := owner.Cleanup(t.Context()); err != nil || closes != 1 {
		t.Fatalf("owner cleanup=%v closes=%d; want nil, 1", err, closes)
	}
}

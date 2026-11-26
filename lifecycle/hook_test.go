package lifecycle_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/zhuud/boot/lifecycle"
)

// TestHookRun 检查单个钩子的空值、错误透传与异常隔离。
func TestHookRun(t *testing.T) {
	failure := errors.New("close failed")
	tests := []struct {
		name      string
		hook      lifecycle.Hook
		wantErr   error
		panicText string
	}{
		{name: "nil"}, {name: "error", hook: func(context.Context) error { return failure }, wantErr: failure},
		{name: "panic", hook: func(context.Context) error { panic("broken") }, panicText: "broken"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.hook.Run(t.Context())
			if tt.panicText != "" {
				if err == nil || !strings.Contains(err.Error(), tt.panicText) {
					t.Fatalf("Run() = %v; want panic containing %q", err, tt.panicText)
				}
				return
			}
			if err != tt.wantErr {
				t.Fatalf("Run() = %v; want %v", err, tt.wantErr)
			}
		})
	}
}

// TestHooksTraversal 检查逆序执行不改变后续正序执行，且两种顺序都收集所有错误。
func TestHooksTraversal(t *testing.T) {
	var calls []int
	first, second := errors.New("first"), errors.New("second")
	hooks := lifecycle.Hooks{func(context.Context) error { calls = append(calls, 1); return first }, nil, func(context.Context) error { calls = append(calls, 2); return second }}
	for _, run := range []lifecycle.Hook{hooks.RunLIFO, hooks.Run} {
		if err := run(t.Context()); !errors.Is(err, first) || !errors.Is(err, second) {
			t.Fatalf("run() = %v; want both errors", err)
		}
	}
	if !slices.Equal(calls, []int{2, 1, 1, 2}) {
		t.Fatalf("calls = %v; want [2 1 1 2]", calls)
	}
}

// TestHooksAlreadyCanceled 验证取消只在阻止派发时产生错误，nil 元素仍算一次派发。
func TestHooksAlreadyCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	tests := []struct {
		name  string
		hooks lifecycle.Hooks
		want  error
	}{
		{name: "empty"},
		{name: "nil hook", hooks: lifecycle.Hooks{nil}, want: context.Canceled},
		{name: "not started", hooks: lifecycle.Hooks{func(context.Context) error {
			t.Error("hook started after cancellation")
			return nil
		}}, want: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, err := range []error{tt.hooks.Run(ctx), tt.hooks.RunLIFO(ctx), tt.hooks.RunAsync(ctx)()} {
				if !errors.Is(err, tt.want) {
					t.Fatalf("canceled run = %v; want %v", err, tt.want)
				}
			}
		})
	}
}

// TestRunAsyncEmptyWait 验证空集合的等待函数在取消前后都可重复调用。
func TestRunAsyncEmptyWait(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wait := (lifecycle.Hooks{}).RunAsync(ctx)
	if wait == nil {
		t.Fatal("RunAsync(empty) returned nil; want callable wait")
	}
	if err := wait(); err != nil {
		t.Fatalf("wait() = %v; want nil", err)
	}
	cancel()
	if err := wait(); err != nil {
		t.Fatalf("wait() after cancel = %v; want nil", err)
	}
}

// TestRunAsyncConcurrentWait 验证等待前已派发钩子，并发等待者共享同一次执行的结果。
func TestRunAsyncConcurrentWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		failure := errors.New("close failed")
		wait := (lifecycle.Hooks{func(context.Context) error {
			close(started)
			<-release
			return failure
		}}).RunAsync(t.Context())
		<-started
		results := make(chan error, 2)
		for range 2 {
			go func() { results <- wait() }()
		}
		close(release)
		first, second := <-results, <-results
		if !errors.Is(first, failure) || first != second {
			t.Fatalf("wait() = (%v, %v); want same result containing %v", first, second, failure)
		}
	})
}

// TestRunAsyncReadyBeforeCancel 验证取消后仍优先读取已投递的成功结果。
func TestRunAsyncReadyBeforeCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		wait := (lifecycle.Hooks{nil, func(context.Context) error { return nil }}).RunAsync(ctx)
		synctest.Wait()
		cancel()
		if err := wait(); err != nil {
			t.Fatalf("wait() = %v; want nil", err)
		}
	})
}

// TestHooksCanceledWait 验证取消等待后仍保留已收集的错误。
func TestHooksCanceledWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		release := make(chan struct{})
		defer close(release)
		failure := errors.New("ready")
		late := errors.New("late")
		hooks := lifecycle.Hooks{func(context.Context) error { return failure }, func(context.Context) error { <-release; return late }}
		wait := hooks.RunAsync(ctx)
		serial := make(chan error, 1)
		go func() {
			serial <- append(slices.Clone(hooks), func(context.Context) error { t.Error("unexpected serial hook after cancellation"); return nil }).Run(ctx)
		}()
		synctest.Wait()
		cancel()
		for _, err := range []error{<-serial, wait(), wait()} {
			if !errors.Is(err, failure) || errors.Is(err, late) || !errors.Is(err, context.Canceled) {
				t.Fatalf("result = %v; want ready and canceled, not late", err)
			}
		}
	})
}

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// Hook 是退出钩子。经 Cleanup 调用时，ctx 带有本次清理的截止时间，钩子应在 ctx 结束前返回。
// 直接调用 [Hooks.Run] 或 [Hooks.RunAsync] 时使用调用方 ctx，不再另加超时。
type Hook func(context.Context) error

// Call 调用钩子，并把 panic 收成 error。
func (h Hook) Call(ctx context.Context) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("hook panic: %v", v)
		}
	}()
	return h(ctx)
}

// Hooks 是一组钩子，可按注册顺序、LIFO 或并行执行。
type Hooks []Hook

// Run 按切片顺序逐个同步调用。每次启动前检查 ctx，已结束则不再启动后面的钩子。
// 当前钩子与 ctx 竞速：ctx 结束后不再等待，未返回的留在后台。
// 返回已完成钩子的聚合错误，不含 ctx.Err()；方法值可直接当作 [Hook] 注册。
func (h Hooks) Run(ctx context.Context) error {
	var errs []error
	for i := 0; i < len(h) && ctx.Err() == nil; i++ {
		result := make(chan error, 1)
		go func() { result <- h[i].Call(ctx) }()
		errs = append(errs, await(ctx, result))
	}
	return errors.Join(errs...)
}

// RunLIFO 倒序 [Hooks.Run]，用于清理：后注册的先停。
func (h Hooks) RunLIFO(ctx context.Context) error {
	reversed := slices.Clone(h)
	slices.Reverse(reversed)
	return reversed.Run(ctx)
}

// RunAsync 立即并行启动全部钩子，即使 ctx 已经结束。返回收集函数：调用它才等待并聚合结果，ctx 结束后不再等待。
// 未完成的结果记为 nil，不含 ctx.Err()。拆成两步是为了在启动与收集之间插入同步钩子。
// 结果 channel 有足够缓冲，被放弃的钩子事后写入不阻塞。
func (h Hooks) RunAsync(ctx context.Context) (wait func(context.Context) error) {
	results := make(chan error, len(h))
	for _, hook := range h {
		go func() { results <- hook.Call(ctx) }()
	}
	return func(ctx context.Context) error {
		var errs []error
		for range h {
			errs = append(errs, await(ctx, results))
		}
		return errors.Join(errs...)
	}
}

// await 等待一个钩子结果；ctx 结束时不再等待，返回 nil。
func await(ctx context.Context, result <-chan error) error {
	// 先非阻塞读一次，避免 ctx 已结束时 select 随机丢掉刚完成的钩子错误。
	select {
	case err := <-result:
		return err
	default:
	}
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return nil
	}
}

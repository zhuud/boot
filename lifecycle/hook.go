package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
)

// Hook 是生命周期钩子；钩子应自行响应 ctx 的取消并及时返回。
type Hook func(context.Context) error

// Run 调用钩子，将 panic 转为错误。nil 钩子不执行。
func (h Hook) Run(ctx context.Context) (err error) {
	if h == nil {
		return nil
	}
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("hook panic: %v", v)
		}
	}()
	return h(ctx)
}

// Hooks 是一组按注册顺序保存的生命周期钩子。空集合无论 ctx 是否已取消都返回成功；
// nil 元素也参与派发，派发后由 [Hook.Run] 作为空操作处理。
type Hooks []Hook

// Run 按注册顺序执行钩子，遇错继续；全部成功才返回 nil。
// 因取消而停止派发或等待时，将 ctx.Err() 与已收集的错误合并。已启动的钩子须自行响应取消。
func (hooks Hooks) Run(ctx context.Context) error {
	if len(hooks) == 0 {
		return nil
	}
	// 同时最多等待一个钩子；取消后留下的缓冲位可接收它的迟到结果。
	result := make(chan error, 1)
	var errs []error
	for _, hook := range hooks {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		go func() { result <- hook.Run(ctx) }()
		received, err := await(ctx, result)
		if err != nil {
			errs = append(errs, err)
		}
		if !received {
			break
		}
	}
	return errors.Join(errs...)
}

// RunLIFO 按注册逆序执行钩子，不改变原切片；其余行为同 [Hooks.Run]。
func (hooks Hooks) RunLIFO(ctx context.Context) error {
	reversed := slices.Clone(hooks)
	slices.Reverse(reversed)
	return reversed.Run(ctx)
}

// RunAsync 并发启动钩子，每次启动前检查取消。返回的等待函数可并发或重复调用，共享首次结果。
// 空集合不派发任务，也不创建结果通道；返回的等待函数始终立即返回 nil。
// 非空集合的等待函数仅在收齐全部成功结果时返回 nil；取消导致未完成时，合并 ctx.Err() 与已收集的错误。
func (hooks Hooks) RunAsync(ctx context.Context) (wait func() error) {
	total := len(hooks)
	if total == 0 {
		return func() error { return nil }
	}
	results := make(chan error, total)
	for _, hook := range hooks {
		if ctx.Err() != nil {
			break
		}
		go func() { results <- hook.Run(ctx) }()
	}
	return sync.OnceValue(func() error {
		var errs []error
		// 只有取消才会少派发；此时 await 收完已就绪结果后返回取消原因。
		for range total {
			received, err := await(ctx, results)
			if err != nil {
				errs = append(errs, err)
			}
			if !received {
				break
			}
		}
		return errors.Join(errs...)
	})
}

// await 等待钩子结果；取消时优先取已就绪的结果，否则返回取消原因并标记未收到结果。
func await(ctx context.Context, result <-chan error) (received bool, err error) {
	select {
	case err := <-result:
		return true, err
	case <-ctx.Done():
		select {
		case err := <-result:
			return true, err
		default:
			return false, ctx.Err()
		}
	}
}

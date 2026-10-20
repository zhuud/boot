// Package lifecycle 按有序阶段协调进程退出钩子。
//
// 核心能力由 [Lifecycle] 实例承载；包级函数是便利入口，全部委托给 [Default] 返回的进程级实例。
// 业务代码通常直接用包级函数注册全局资源，启动框架和测试可以用 [New] 创建独立实例。
//
// 框架管信号时，在停止路径调用 [Lifecycle.Cleanup]，不要再调用 [Lifecycle.Wait]。
// 钩子 ctx 取调用方截止时间与 [WithTimeout] 中更早的一个；调用方没有截止时间时，只有 WithTimeout 生效。
//
// 独立进程（没有框架信号处理）：
//
//	lifecycle.Register(server.Stop, lifecycle.Drain())
//	lifecycle.RegisterCloser(db)
//	lifecycle.Register(flush, lifecycle.Async())
//	if err := lifecycle.Wait(); err != nil {
//		slog.Error("cleanup", "error", err)
//	}
//
// Cleanup 先跑 drain 再跑 cleanup。每个阶段内异步钩子先全部启动，与同步 LIFO 重叠，同步链返回后才收集。
// ctx 在进入阶段时已经结束，或在该阶段执行中结束：不再等待、不再启动剩余同步钩子，后续阶段不进入；该阶段的异步钩子在进入时已经启动。
// ctx 在阶段间隔中结束时，间隔立即结束，下一阶段仍进入，并适用上一条。
// 未结束的钩子留在后台；进程是否退出由 main 决定，卡死的清理最终由编排器的 SIGKILL 兜底。
// 实例必须用 [New] 创建。
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// DefaultTimeout 是未单独设置时的清理预算。
const DefaultTimeout = 30 * time.Second

const defaultPhaseDelay = 2500 * time.Millisecond

// DefaultSignals 是未传信号时的停止信号。
var DefaultSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM}

// phase 是钩子所属的执行阶段，Cleanup 按枚举顺序依次执行。
type phase uint8

const (
	phaseDrain phase = iota
	phaseCleanup
	phaseCount
)

// phaseHooks 是一个阶段内的两列钩子：同步 LIFO 与并行。
type phaseHooks struct {
	serial   Hooks
	parallel Hooks
}

type hookOptions struct {
	// 钩子所属的执行阶段
	phase phase
	// 是否并行执行该钩子
	async bool
}

// HookOption 配置通过 [Lifecycle.Register] 注册的钩子。
type HookOption func(*hookOptions)

// Drain 把钩子放到资源清理之前的 drain 阶段。
// 与 Async() 组合可并行 drain；默认是同步 LIFO。
func Drain() HookOption {
	return func(options *hookOptions) { options.phase = phaseDrain }
}

// Async 在所属阶段（Drain 或 cleanup）内并行运行该钩子。
func Async() HookOption {
	return func(options *hookOptions) { options.async = true }
}

// config 是 Lifecycle 的构造期配置，构造完成后不再变化。
type config struct {
	timeout    time.Duration
	phaseDelay time.Duration
}

// Option 配置 [New] 创建的 Lifecycle。
type Option func(*config)

// WithTimeout 设置一次清理的预算：到期后钩子 ctx 结束，Cleanup 放弃等待并返回 abandoned 错误。
// 默认 30 秒；非正值被忽略，保留当前值，清理始终有上限。经 Cleanup(ctx) 调用时与调用方 ctx 取更早的截止时间。
func WithTimeout(d time.Duration) Option {
	return func(config *config) {
		if d > 0 {
			config.timeout = d
		}
	}
}

// WithPhaseDelay 设置相邻非空阶段之间的等待，用于停流量后等待负载均衡摘除。
// 默认 2.5 秒；非正值禁用，并覆盖先前的正数。清理 ctx 结束时不再等待。
func WithPhaseDelay(d time.Duration) Option {
	return func(config *config) { config.phaseDelay = d }
}

var (
	defaultMu        sync.RWMutex
	defaultLifecycle = New()
	// bootstrap 是没有 owner 的占位实例，承接 main 或框架接管之前（init、配置加载期）的包级注册。
	bootstrap = defaultLifecycle
)

// Default 返回进程级 Lifecycle，包级函数全部作用于它。
func Default() *Lifecycle {
	defaultMu.RLock()
	defer defaultMu.RUnlock()
	return defaultLifecycle
}

// SetDefault 替换进程级 Lifecycle；nil 被忽略。
// 被替换的是占位实例时，其上尚未清理的钩子迁入 l，视为此刻注册、相对顺序不变；
// 被替换的是有 owner 的实例时不迁移，钩子归原实例。
func SetDefault(lifecycle *Lifecycle) {
	if lifecycle == nil {
		return
	}
	defaultMu.Lock()
	previous := defaultLifecycle
	defaultLifecycle = lifecycle
	defaultMu.Unlock()
	if previous == bootstrap {
		lifecycle.adopt(previous)
	}
}

// Register 作用于 [Default]，见 [Lifecycle.Register]。
func Register(hook Hook, options ...HookOption) { Default().Register(hook, options...) }

// RegisterCloser 作用于 [Default]，见 [Lifecycle.RegisterCloser]。
func RegisterCloser(c io.Closer, options ...HookOption) { Default().RegisterCloser(c, options...) }

// Cleanup 作用于 [Default]，见 [Lifecycle.Cleanup]。
func Cleanup(ctx context.Context) error { return Default().Cleanup(ctx) }

// Wait 作用于 [Default]，见 [Lifecycle.Wait]。
func Wait(signals ...os.Signal) error { return Default().Wait(signals...) }

// Done 作用于 [Default]，见 [Lifecycle.Done]。
func Done() <-chan struct{} { return Default().Done() }

// Lifecycle 是一组退出钩子及其一次性清理状态。
//
// 必须通过 [New] 创建，零值不能用；Lifecycle 不得复制。
// Cleanup 只会执行一次，因此一个 Lifecycle 对应一次进程或实例的退出。
// [Lifecycle.Done] 在 Cleanup 返回后关闭，只表示协调器已返回，不表示钩子已结束或资源已释放。
type Lifecycle struct {
	config

	mu         sync.Mutex
	stopping   bool
	registered [phaseCount]phaseHooks

	cleanupOnce sync.Once
	cleanupErr  error
	done        chan struct{} // Cleanup 返回后关闭；只表示协调器已返回，不表示钩子已结束
}

// New 创建一个独立的 Lifecycle；nil Option 被忽略。
func New(options ...Option) *Lifecycle {
	l := &Lifecycle{
		timeout:    DefaultTimeout,
		phaseDelay: defaultPhaseDelay,
		done:       make(chan struct{}),
	}
	for _, option := range options {
		if option != nil {
			option(&l.config)
		}
	}
	return l
}

// Register 追加一个清理钩子（默认同步 LIFO）；nil hook 被忽略。
// Cleanup 已经开始后，hook 立即用 context.Background 异步执行，不再入队。
// 使用 Background 是因为清理 ctx 可能已结束，迟到的钩子不应再被同一份预算取消。
func (l *Lifecycle) Register(hook Hook, options ...HookOption) {
	if hook == nil {
		return
	}
	if !l.TryRegister(hook, options...) {
		go func() { _ = hook.Call(context.Background()) }()
	}
}

// TryRegister 原子地注册清理钩子；nil hook 或 Cleanup 已开始时返回 false，不执行钩子。
// 需要先注册释放动作、再获取资源的调用方可据此拒绝启动，避免迟到钩子脱离清理预算。
// options 与 [Lifecycle.Register] 相同。
func (l *Lifecycle) TryRegister(hook Hook, options ...HookOption) bool {
	if hook == nil {
		return false
	}
	registration := hookOptions{phase: phaseCleanup}
	for _, option := range options {
		if option != nil {
			option(&registration)
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopping {
		return false
	}
	hooks := &l.registered[registration.phase]
	if registration.async {
		hooks.parallel = append(hooks.parallel, hook)
	} else {
		hooks.serial = append(hooks.serial, hook)
	}
	return true
}

// RegisterCloser 把 c.Close 注册为钩子；Close 不接收 ctx，超时只能靠 Cleanup 放弃等待兜底。
func (l *Lifecycle) RegisterCloser(closer io.Closer, options ...HookOption) {
	if closer == nil {
		return
	}
	l.Register(func(context.Context) error { return closer.Close() }, options...)
}

// adopt 把 previous 上尚未清理的钩子取出，按原阶段和同步/异步属性依次 Register 到 l；previous 上不再保留。
// previous 已开始 Cleanup 时钩子归它执行，不迁移。取出后再注册，两把锁不同时持有。
func (l *Lifecycle) adopt(previous *Lifecycle) {
	if previous == l {
		return
	}
	previous.mu.Lock()
	if previous.stopping {
		previous.mu.Unlock()
		return
	}
	moved := previous.registered
	previous.registered = [phaseCount]phaseHooks{}
	previous.mu.Unlock()

	for p, hooks := range moved {
		inPhase := func(options *hookOptions) { options.phase = phase(p) }
		for _, hook := range hooks.serial {
			l.Register(hook, inPhase)
		}
		for _, hook := range hooks.parallel {
			l.Register(hook, inPhase, Async())
		}
	}
}

// Cleanup 执行已注册钩子一次，重复调用安全并返回相同的 error。
// 钩子收到的 ctx 派生自调用方 ctx，并叠加 WithTimeout，取更早的截止时间。
// ctx 在进入阶段时已经结束，或在该阶段执行中结束：不再等待正在运行的钩子，不再启动尚未开始的同步钩子，后续阶段不进入。该阶段的异步钩子在进入时已经全部启动。
// ctx 在阶段间隔中结束时，间隔立即返回，下一阶段仍会进入，并适用上一条。
// 返回已完成钩子的错误，并附带 lifecycle cleanup abandoned: <ctx.Err()>。
// 未返回的钩子留在后台，进程应随后退出。[Done] 随 Cleanup 返回关闭，不表示这些钩子已结束。
func (l *Lifecycle) Cleanup(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	l.cleanupOnce.Do(func() {
		l.mu.Lock()
		l.stopping = true
		pending := l.registered
		l.registered = [phaseCount]phaseHooks{}
		l.mu.Unlock()
		defer close(l.done)

		ctx, cancel := context.WithTimeout(ctx, l.timeout)
		defer cancel()

		var errs []error
		ranPhase := false
		for _, hooks := range pending {
			if len(hooks.serial) == 0 && len(hooks.parallel) == 0 {
				continue
			}
			if ranPhase {
				sleep(ctx, l.phaseDelay)
			}
			// 异步钩子先全部拉起，与同步 LIFO 并行跑，最后收集结果
			wait := hooks.parallel.RunAsync(ctx)
			errs = append(errs, hooks.serial.RunLIFO(ctx), wait(ctx))
			if ctx.Err() != nil {
				errs = append(errs, fmt.Errorf("lifecycle cleanup abandoned: %w", ctx.Err()))
				break
			}
			ranPhase = true
		}
		l.cleanupErr = errors.Join(errs...)
	})
	return l.cleanupErr
}

// Wait 阻塞直到收到信号或别处的 Cleanup 已返回，然后执行 Cleanup 并返回其错误。
// 未传信号时使用 [DefaultSignals]（SIGINT、SIGTERM）；传入的信号整组替换默认值。
// 清理预算只由 WithTimeout 决定，信号本身不取消清理；程序内主动退出直接调用 Cleanup，Wait 会随之返回同一个 error。
//
// 不要与同样处理信号的框架一起使用；改从框架的 stop 钩子调用 Cleanup。
func (l *Lifecycle) Wait(signals ...os.Signal) error {
	if len(signals) == 0 {
		signals = DefaultSignals
	}
	trigger, stop := signal.NotifyContext(context.Background(), signals...)
	defer stop()

	select {
	case <-trigger.Done():
	case <-l.Done():
	}
	return l.Cleanup(context.Background())
}

// Done 在 Cleanup 返回后关闭，包括放弃等待的情况。
// 只表示协调器已经返回，供 Wait 或其他 select 汇合；
// 不表示钩子已全部结束，也不表示资源已释放。收到后不能假定可以安全复用这些资源。
func (l *Lifecycle) Done() <-chan struct{} { return l.done }

// sleep 等待阶段间隔；ctx 结束时立即返回。
func sleep(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

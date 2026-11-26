// Package lifecycle 协调退出钩子：先摘流（[Drain]），再释放资源。应用自行监听信号并决定何时调用 [Lifecycle.Cleanup]。
// [New] 创建独立实例；包级函数使用 [Default]。
package lifecycle

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

// DefaultTimeout 是 Lifecycle 未单独配置时使用的最大清理时长。
const DefaultTimeout = 30 * time.Second

const defaultPhaseDelay = 2500 * time.Millisecond

// phase 是钩子所属的执行阶段，Cleanup 按枚举顺序依次执行。
type phase uint8

const (
	phaseDrain phase = iota
	phaseCleanup
	phaseCount
)

// phaseHooks 保存一个阶段内的串行钩子和异步钩子。串行钩子清理时按 LIFO 执行。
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

// HookOption 配置钩子的阶段和执行方式。
type HookOption func(*hookOptions)

// Drain 将钩子放入资源清理前的 Drain 阶段。
// 可与 Async 组合；未组合时按注册逆序同步执行。
func Drain() HookOption {
	return func(options *hookOptions) { options.phase = phaseDrain }
}

// Async 将钩子标记为异步执行，使其与同阶段的串行钩子并行启动。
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

// WithTimeout 设置一次 Cleanup 的最大时长。到期后钩子 Context 被取消，Cleanup 放弃等待并返回包含超时原因的错误。
// 默认 30 秒；非正值忽略，保留当前配置。调用方 Context 的取消或截止时间可能使 Cleanup 更早结束。
func WithTimeout(d time.Duration) Option {
	return func(config *config) {
		if d > 0 {
			config.timeout = d
		}
	}
}

// WithPhaseDelay 设置相邻非空阶段之间的等待时长，用于停流量后等待负载均衡摘除。
// 默认 2.5 秒；非正值禁用等待。ctx 取消会提前结束等待。
func WithPhaseDelay(d time.Duration) Option {
	return func(config *config) { config.phaseDelay = d }
}

var (
	defaultMu        sync.RWMutex
	defaultLifecycle = New()
	// bootstrap 是没有 owner 的占位实例，承接 main 或框架接管之前（init、配置加载期）的包级注册。
	bootstrap = defaultLifecycle
)

// Default 返回当前进程级实例。之后调用 [SetDefault] 不会改变已取得指针的指向。
func Default() *Lifecycle {
	defaultMu.RLock()
	defer defaultMu.RUnlock()
	return defaultLifecycle
}

// SetDefault 替换包级函数使用的 Lifecycle；nil 被忽略。
// 如果当前默认实例仍是启动占位实例，则将其尚未清理的钩子迁入新实例；
// 替换普通实例时不迁移。应在启动期串行接管：已经取得旧实例的注册仍可能写入旧队列。
func SetDefault(lifecycle *Lifecycle) {
	if lifecycle == nil {
		return
	}
	defaultMu.Lock()
	defer defaultMu.Unlock()
	if defaultLifecycle == bootstrap {
		lifecycle.adopt(bootstrap)
	}
	defaultLifecycle = lifecycle
}

// Register 作用于 [Default]，见 [Lifecycle.Register]。
func Register(hook Hook, options ...HookOption) { Default().Register(hook, options...) }

// RegisterCloser 作用于 [Default]，见 [Lifecycle.RegisterCloser]。
func RegisterCloser(c io.Closer, options ...HookOption) { Default().RegisterCloser(c, options...) }

// Cleanup 作用于 [Default]，见 [Lifecycle.Cleanup]。
func Cleanup(ctx context.Context) error { return Default().Cleanup(ctx) }

// Done 作用于 [Default]，见 [Lifecycle.Done]。
func Done() <-chan struct{} { return Default().Done() }

// Lifecycle 管理分阶段执行的退出钩子，每个实例只清理一次。
// 零值不可用；请通过 [New] 创建，创建后不得复制。
type Lifecycle struct {
	config

	mu         sync.Mutex
	stopping   bool
	registered [phaseCount]phaseHooks

	cleanupOnce sync.Once
	cleanupErr  error
	done        chan struct{} // 关闭表示清理结果已确定，不保证钩子均已退出。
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

// Register 注册钩子，默认在资源清理阶段逆序执行。队列冻结后改用 [context.Background] 在后台执行，
// 不受清理预算约束，错误也不计入清理结果。需确认入队时用 [Lifecycle.TryRegister]。
func (l *Lifecycle) Register(hook Hook, options ...HookOption) {
	if !l.TryRegister(hook, options...) {
		go func() { _ = hook.Run(context.Background()) }()
	}
}

// RegisterCloser 将 closer.Close 注册为退出钩子。Close 不接收 Context，因此超时时只能放弃等待，不能中断 Close。
func (l *Lifecycle) RegisterCloser(closer io.Closer, options ...HookOption) {
	if closer == nil {
		return
	}
	l.Register(func(context.Context) error { return closer.Close() }, options...)
}

// TryRegister 在清理开始前将钩子加入队列并返回 true；清理已经开始则返回 false，不执行钩子。
// 注册与关闭队列互斥，但不保证资源在钩子执行前完成初始化。nil 钩子也可入队，执行时不做任何操作。
func (l *Lifecycle) TryRegister(hook Hook, options ...HookOption) bool {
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

// Cleanup 冻结队列并清理一次。后续调用等待首次结果，不受自身 ctx 影响。
// 各阶段共用首次调用的 ctx（nil 视为 [context.Background]），总时长受 [WithTimeout] 限制。
// 每阶段先派发并行钩子，再逆序执行串行钩子，最后收集并行结果。
// 空队列或全部成功返回 nil；否则合并已收集的错误。因取消未完成时，结果包含 ctx.Err()；已启动的钩子可能仍在运行。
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
			if err := ctx.Err(); err != nil {
				// 还有非空阶段未执行；已收集的业务错误也必须保留。
				if !errors.Is(errors.Join(errs...), err) {
					errs = append(errs, err)
				}
				break
			}
			parallelErr := hooks.parallel.RunAsync(ctx)
			serialErr := hooks.serial.RunLIFO(ctx)
			errs = append(errs, serialErr, parallelErr())
			ranPhase = true
		}
		l.cleanupErr = errors.Join(errs...)
	})
	return l.cleanupErr
}

// Done 返回一个通道，在 [Lifecycle.Cleanup] 的结果确定时关闭，无论清理成功、失败还是超时。
// 通道关闭不代表所有钩子都已退出或资源都已释放。
func (l *Lifecycle) Done() <-chan struct{} { return l.done }

// adopt 将占位实例中尚未清理的钩子迁入新实例，并保留原阶段和同步/异步属性。
// 如果旧实例已经开始 Cleanup，则不迁移；迁移过程不同时持有两个实例的锁。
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

	for phaseIndex, hooks := range moved {
		inPhase := func(options *hookOptions) { options.phase = phase(phaseIndex) }
		for _, hook := range hooks.serial {
			l.Register(hook, inPhase)
		}
		for _, hook := range hooks.parallel {
			l.Register(hook, inPhase, Async())
		}
	}
}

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

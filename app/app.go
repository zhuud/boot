// Package app 协调常驻进程的一次运行：启动钩子 → 并发启动 Server → 等待就绪 → 阻塞运行 → 分阶段优雅停止。
//
// 停止统一交给 App 私有的 [lifecycle.Lifecycle]，Run 返回前执行一次 Cleanup：
// 先摘流（撤销 [App.Ready]、BeforeStop、Drain 钩子），等待 [WithDrainDelay]，
// 再停止 Server、释放 Lifecycle 上登记的资源，最后执行 AfterStop。
package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"uuid"

	"github.com/zhuud/boot/lifecycle"
)

var (
	// ErrAlreadyRun 表示 App 已经运行或运行过；一个实例只能 Run 一次。
	ErrAlreadyRun = errors.New("already run")
	// ErrCleanedUp 表示 Run 完成启动前 Lifecycle 已经开始清理。
	ErrCleanedUp = errors.New("lifecycle already cleaned up")
	// ErrServerExited 表示 Server.Start 在停止请求前返回了 nil。
	ErrServerExited = errors.New("server exited before stop")
)

// Server 是由 App 管理的长期服务。
//
// Start 应阻塞到服务结束。停止流程进入 Server 阶段时，App 取消 Start 的 ctx 并并发调用各服务的 Stop。
// 停止请求前 Start 返回（无论是否出错）都会让 App 停止，返回 nil 记为 [ErrServerExited]；
// 停止后返回的 context.Canceled 视为正常结束，http.ErrServerClosed 这类“已关闭”错误由实现自行转换为 nil。
// Stop 可能在 Start 之前或 Start 初始化中途被调用，实现需同步资源的创建与释放。
// 实现 fmt.Stringer 可指定错误信息中的服务名，默认用类型名。
type Server interface {
	Start(context.Context) error
	Stop(context.Context) error
}

// Readier 是 Server 的可选接口。Ready 返回的通道在服务可以接收流量时关闭，
// App 等全部 Readier 就绪后才执行 AfterStart 并把 [App.Ready] 置为 true。
// 通道应在构造时创建；返回 nil 表示无需等待。等待受 [WithStartTimeout] 约束。
type Readier interface {
	Ready() <-chan struct{}
}

// ServerFuncs 用函数适配 Server；StartFunc 必须设置，StopFunc 可选。Name 用于错误信息。
type ServerFuncs struct {
	Name      string
	StartFunc func(context.Context) error
	StopFunc  func(context.Context) error
}

// String 返回 Name；为空时 App 改用类型名。
func (s ServerFuncs) String() string { return s.Name }

// Start 启动服务；未配置 StartFunc 时返回错误。
func (s ServerFuncs) Start(ctx context.Context) error {
	if s.StartFunc == nil {
		return errors.New("server start function is nil")
	}
	return s.StartFunc(ctx)
}

// Stop 停止服务；未配置 StopFunc 时返回 nil，此时服务只能通过 Start 的 ctx 取消退出。
func (s ServerFuncs) Stop(ctx context.Context) error {
	if s.StopFunc == nil {
		return nil
	}
	return s.StopFunc(ctx)
}

// Info 是注入应用 Context 的只读信息。
type Info struct {
	Id        string
	Name      string
	Version   string
	Endpoints []string // 对外发布的服务地址，如 grpc://orders:9090；不用于配置监听。
	Metadata  map[string]string
}

func (info Info) clone() Info {
	info.Endpoints = slices.Clone(info.Endpoints)
	info.Metadata = maps.Clone(info.Metadata)
	return info
}

type infoKey struct{}

// NewContext 返回携带应用信息副本的 Context。
func NewContext(ctx context.Context, info Info) context.Context {
	return context.WithValue(ctx, infoKey{}, info.clone())
}

// FromContext 读取 Context 中的应用信息副本。Run 传给钩子和 Server 的 ctx 都携带它。
func FromContext(ctx context.Context) (Info, bool) {
	info, ok := ctx.Value(infoKey{}).(Info)
	return info.clone(), ok
}

// config 只保存构造配置；New 返回后不再修改。
type config struct {
	info Info

	servers []Server

	beforeStart lifecycle.Hooks
	afterStart  lifecycle.Hooks
	beforeStop  lifecycle.Hooks
	afterStop   lifecycle.Hooks

	signals    []os.Signal
	signalsSet bool // 调用过 WithSignals；未调用时 New 使用默认信号。

	startTimeout time.Duration
	stopTimeout  time.Duration
	drainDelay   time.Duration
}

// App 管理 Server 与启动、停止钩子。一个实例只能成功 Run 一次；Stop、Ready、Info 可并发调用。
type App struct {
	config
	lifecycle *lifecycle.Lifecycle

	stop     chan struct{}
	stopOnce sync.Once
	running  atomic.Bool
	ready    atomic.Bool
}

// Option 配置 App。
type Option func(*config)

// WithId 设置应用实例 Id；默认随机 UUID。
func WithId(id string) Option { return func(config *config) { config.info.Id = id } }

// WithName 设置应用名；默认 "app"，经 [RunE] 创建时默认 root 命令名。
func WithName(name string) Option { return func(config *config) { config.info.Name = name } }

// WithVersion 设置应用版本；经 [RunE] 创建时默认 root 命令的 Version。
func WithVersion(version string) Option {
	return func(config *config) { config.info.Version = version }
}

// WithEndpoints 按顺序追加对外发布的服务地址，不启动监听或注册服务。
func WithEndpoints(endpoints ...string) Option {
	endpoints = slices.Clone(endpoints)
	return func(config *config) { config.info.Endpoints = append(config.info.Endpoints, endpoints...) }
}

// WithMetadata 合并应用元数据，同名键后者覆盖前者。
func WithMetadata(metadata map[string]string) Option {
	metadata = maps.Clone(metadata)
	return func(config *config) {
		if config.info.Metadata == nil {
			config.info.Metadata = maps.Clone(metadata)
			return
		}
		maps.Copy(config.info.Metadata, metadata)
	}
}

// WithSignals 设置触发停止的系统信号，nil 被忽略。首次调用替换默认的 SIGINT、SIGTERM，后续调用累加；
// 只调用 WithSignals() 不传参数表示不监听任何信号，适合嵌入其他进程或测试。
func WithSignals(signals ...os.Signal) Option {
	signals = slices.DeleteFunc(slices.Clone(signals), func(signal os.Signal) bool { return signal == nil })
	return func(config *config) {
		config.signals = append(config.signals, signals...)
		config.signalsSet = true
	}
}

// WithStartTimeout 设置启动预算，覆盖 BeforeStart、等待 Readier 就绪和 AfterStart，不含 Server 运行期。
// 超时后 Run 返回包含 context.DeadlineExceeded 的错误并照常清理。默认不限制；非正值表示不限制。
func WithStartTimeout(timeout time.Duration) Option {
	return func(config *config) { config.startTimeout = max(timeout, 0) }
}

// WithStopTimeout 设置一次清理的总预算，含摘流等待；默认 [lifecycle.DefaultTimeout]，非正值忽略。
// 部署在 Kubernetes 时应小于 terminationGracePeriodSeconds，否则进程可能在清理完成前被强杀。
func WithStopTimeout(timeout time.Duration) Option {
	return func(config *config) {
		if timeout > 0 {
			config.stopTimeout = timeout
		}
	}
}

// WithDrainDelay 设置摘流阶段之后、停止 Server 之前的等待，让负载均衡或注册中心先摘除实例。
// App 就绪过，或存在 BeforeStop、Drain 钩子时生效，计入停止预算。默认 0；负值忽略。
func WithDrainDelay(delay time.Duration) Option {
	return func(config *config) {
		if delay >= 0 {
			config.drainDelay = delay
		}
	}
}

// WithServers 追加由 App 管理的 Server，nil 被忽略。Start 按追加顺序并发派发；Stop 并发执行，不保证顺序。
func WithServers(servers ...Server) Option {
	servers = slices.DeleteFunc(slices.Clone(servers), func(server Server) bool { return server == nil })
	return func(config *config) { config.servers = append(config.servers, servers...) }
}

// WithBeforeStart 追加启动前钩子，在 Server 启动前按追加顺序串行执行，任一失败即中止启动。
// ctx 在停止请求或启动超时时取消，只用于中断启动；需随应用存活的后台任务应作为 Server。
// 取消后 Run 不再等待仍在执行的启动钩子，直接进入清理，迟到的结果被丢弃；钩子须响应取消并尽快返回。
func WithBeforeStart(hooks ...lifecycle.Hook) Option {
	hooks = keepHooks(hooks)
	return func(config *config) { config.beforeStart = append(config.beforeStart, hooks...) }
}

// WithAfterStart 追加启动后钩子，在全部 Start 已派发且 Readier 已就绪后按追加顺序执行，适合注册服务发现。
// 未实现 Readier 的 Server 不保证此时已在监听。ctx 语义同 [WithBeforeStart]。
func WithAfterStart(hooks ...lifecycle.Hook) Option {
	hooks = keepHooks(hooks)
	return func(config *config) { config.afterStart = append(config.afterStart, hooks...) }
}

// WithBeforeStop 追加摘流钩子，在摘流等待和停止 Server 之前按追加顺序执行，适合从注册中心注销。
// 只要 Run 进入清理就会执行，包括启动失败；钩子需容忍对应的启动步骤未完成。
func WithBeforeStop(hooks ...lifecycle.Hook) Option {
	hooks = keepHooks(hooks)
	return func(config *config) { config.beforeStop = append(config.beforeStop, hooks...) }
}

// WithAfterStop 追加最终清理钩子，在 Server 停止和 Lifecycle 上的资源释放之后按追加顺序执行；启动失败时同样执行。
func WithAfterStop(hooks ...lifecycle.Hook) Option {
	hooks = keepHooks(hooks)
	return func(config *config) { config.afterStop = append(config.afterStop, hooks...) }
}

// New 创建应用实例，并通过 [lifecycle.SetDefault] 把实例的 Lifecycle 设为进程级 Default：
// 此前经包级函数登记的启动期钩子迁入本实例，此后的包级注册也由本实例清理。
// 默认 Id 为随机 UUID、Name 为 "app"，监听 SIGINT 和 SIGTERM，停止预算为 [lifecycle.DefaultTimeout]。
func New(options ...Option) *App {
	config := config{
		info:        Info{Id: uuid.New().String(), Name: "app"},
		stopTimeout: lifecycle.DefaultTimeout,
	}
	for _, option := range options {
		if option != nil {
			option(&config)
		}
	}
	if !config.signalsSet {
		config.signals = []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	}

	app := &App{
		config: config,
		stop:   make(chan struct{}),
	}
	app.lifecycle = lifecycle.New(lifecycle.WithTimeout(app.stopTimeout), lifecycle.WithPhaseDelay(app.drainDelay))

	// 先登记实例级钩子再接管 Default：串行钩子按注册逆序执行，
	// 使 AfterStop 排在迁入的全局资源和 Run 期间登记的 Server 停止之后。
	if len(app.afterStop) > 0 {
		app.lifecycle.Register(app.afterStop.Run)
	}
	if len(app.beforeStop) > 0 {
		app.lifecycle.Register(app.beforeStop.Run, lifecycle.Drain())
	}
	lifecycle.SetDefault(app.lifecycle)
	return app
}

// Info 返回应用信息副本。
func (app *App) Info() Info {
	return app.info.clone()
}

// Lifecycle 返回应用的生命周期协调器。登记在其上的钩子在停止 Server 之后、AfterStop 之前执行。
func (app *App) Lifecycle() *lifecycle.Lifecycle { return app.lifecycle }

// Ready 报告 App 是否已完成启动且尚未开始停止，可直接用于就绪探针。
// 启动全部完成（含 AfterStart）后为 true；停止请求或清理开始时立即回到 false，并且不会再变为 true。
func (app *App) Ready() bool { return app.ready.Load() }

// Stop 幂等地请求停止，不等待清理完成；实际清理由 Run 执行。Run 之前调用会让 Run 跳过全部启动步骤。
func (app *App) Stop() {
	if app.stop != nil {
		app.stopOnce.Do(func() { close(app.stop) })
	}
}

// Run 启动应用并阻塞到停止请求，然后执行一次清理，返回启动、运行和清理错误的聚合结果。
//
// 停止请求包括：ctx 结束、收到信号、调用 [App.Stop]、任一 Server 的 Start 返回、外部开始清理 Lifecycle。
// 停止请求打断启动属于正常退出，不计为错误。ctx 的取消只请求停止，不会传给清理流程，清理只受 [WithStopTimeout] 约束。
// 首个信号触发优雅停止后恢复信号的默认处理：清理卡住时再次发送信号，进程按系统默认行为立即终止。
func (app *App) Run(ctx context.Context) (runError error) {
	if app.lifecycle == nil || app.stop == nil {
		return errors.New("app is not initialized")
	}
	if !app.running.CompareAndSwap(false, true) {
		return ErrAlreadyRun
	}
	select {
	case <-app.lifecycle.Done(): // Cleanup 只能执行一次；Run 开始前已清理的实例不能再次启动。
		return ErrCleanedUp
	default:
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = NewContext(ctx, app.info)

	// runCtx 在停止请求时取消。不监听信号时不能调用 NotifyContext：不传信号表示接收全部信号。
	var runCtx context.Context
	var cancelRun context.CancelFunc
	if len(app.signals) == 0 {
		runCtx, cancelRun = context.WithCancel(ctx)
	} else {
		runCtx, cancelRun = signal.NotifyContext(ctx, app.signals...)
	}
	defer cancelRun()
	go func() {
		select {
		case <-app.stop:
		case <-app.lifecycle.Done(): // 兜底：启动完成前被外部清理。
		case <-runCtx.Done():
		}
		// 取消并注销信号监听，恢复默认处理。Run 返回时 defer 同样会取消，协程随之退出。
		cancelRun()
	}()

	// 清理沿用 ctx 的值但不继承取消；Server 的 ctx 只在停止流程进入 Server 阶段时取消。
	cleanupCtx := context.WithoutCancel(ctx)
	serverCtx, cancelServer := context.WithCancel(cleanupCtx)
	defer cancelServer() // 预算在摘流阶段耗尽、Server 停止钩子未执行时兜底。
	defer func() {
		app.ready.Store(false)
		runError = errors.Join(runError, app.lifecycle.Cleanup(cleanupCtx))
	}()

	if err := app.start(runCtx, serverCtx, cancelServer); err != nil {
		return err
	}
	<-runCtx.Done()
	return nil
}

// start 在启动预算内依次执行 BeforeStart、派发 Server、等待 Readier、AfterStart，成功后标记就绪。
// 停止请求打断启动时返回 nil，由 Run 照常清理；其余失败带阶段名返回。
func (app *App) start(runCtx, serverCtx context.Context, cancelServer context.CancelFunc) error {
	select {
	case <-app.stop: // Run 前已请求停止，不执行任何启动步骤。
		return nil
	default:
	}
	startCtx := runCtx
	if app.startTimeout > 0 {
		var cancelStart context.CancelFunc
		startCtx, cancelStart = context.WithTimeout(runCtx, app.startTimeout)
		defer cancelStart()
	}

	if err := app.beforeStart.Run(startCtx); err != nil {
		return startError(runCtx, "before start", err)
	}
	if runCtx.Err() != nil {
		return nil
	}
	runs, err := app.startServers(serverCtx, cancelServer)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.ready == nil {
			continue
		}
		select {
		case <-run.ready:
		case <-startCtx.Done(): // Server 提前退出会请求停止，也从这里离开。
			return startError(runCtx, "wait server "+run.name+" ready", startCtx.Err())
		}
	}
	if err := app.afterStart.Run(startCtx); err != nil {
		return startError(runCtx, "after start", err)
	}

	// 就绪后才登记：只有对外服务过的实例才需要摘流等待；异步摘流钩子在清理开始时最先派发。
	if !app.lifecycle.TryRegister(app.markStopping, lifecycle.Drain(), lifecycle.Async()) {
		return ErrCleanedUp
	}
	app.ready.Store(runCtx.Err() == nil)
	return nil
}

// markStopping 是就绪后登记的异步摘流钩子：清理一开始就撤销就绪，并让 Run 结束等待。
// 它保证外部直接调用 Cleanup 时行为与 Stop 一致，也让 [WithDrainDelay] 不依赖用户是否登记了 Drain 钩子。
func (app *App) markStopping(context.Context) error {
	app.ready.Store(false)
	app.Stop()
	return nil
}

// serverRun 记录一个 Server 的运行状态；done 关闭后 err 才可读。
type serverRun struct {
	name  string
	start lifecycle.Hook
	ready <-chan struct{}
	done  chan struct{}
	err   error
}

// startServers 登记统一的 Server 停止钩子后并发派发全部 Start；任一 Start 返回都会请求 App 停止。
// 停止钩子先取消 serverCtx 并并发调用全部 Stop，再等待各 Start 返回；
// 预算耗尽时放弃等待并报告超时，未返回的 Start 留在后台，结果不再计入。
func (app *App) startServers(serverCtx context.Context, cancelServer context.CancelFunc) ([]*serverRun, error) {
	if len(app.servers) == 0 {
		return nil, nil
	}
	runs := make([]*serverRun, len(app.servers))
	stops := make(lifecycle.Hooks, len(app.servers))
	for i, server := range app.servers {
		name := serverName(server)
		runs[i] = &serverRun{name: name, start: serverHook("start", name, server.Start), done: make(chan struct{})}
		if readier, ok := server.(Readier); ok {
			runs[i].ready = readier.Ready()
		}
		stops[i] = serverHook("stop", name, server.Stop)
	}

	// 先登记再派发：外部并发 Cleanup 时，要么本钩子负责停止全部 Server，要么一个都不启动。
	if !app.lifecycle.TryRegister(func(ctx context.Context) error {
		cancelServer()
		errs := []error{stops.RunAsync(ctx)()}
		for _, run := range runs {
			select {
			case <-run.done:
			case <-ctx.Done():
			}
		}
		pending := false
		for _, run := range runs {
			select {
			case <-run.done:
				errs = append(errs, run.err)
			default:
				pending = true
			}
		}
		err := errors.Join(errs...)
		if pending && !errors.Is(err, ctx.Err()) {
			err = errors.Join(err, ctx.Err())
		}
		return err
	}) {
		return nil, ErrCleanedUp
	}

	for _, run := range runs {
		go func() {
			defer app.Stop()
			defer close(run.done)
			run.err = run.run(serverCtx)
		}()
	}
	return runs, nil
}

// run 执行 Start，并按返回时是否已请求停止归类结果。
func (run *serverRun) run(ctx context.Context) error {
	if ctx.Err() != nil { // 停止已经开始，不再启动。
		return nil
	}
	err := run.start(ctx)
	if ctx.Err() == nil {
		if err == nil {
			return fmt.Errorf("start server %s: %w", run.name, ErrServerExited)
		}
		return err
	}
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// serverHook 把 Server 方法包装为钩子：错误带上操作名和服务名，panic 转为该服务的错误。
func serverHook(operation, name string, method func(context.Context) error) lifecycle.Hook {
	return func(ctx context.Context) (err error) {
		defer func() {
			if value := recover(); value != nil {
				err = fmt.Errorf("%s server %s: panic: %v", operation, name, value)
			}
		}()
		if err = method(ctx); err != nil {
			return fmt.Errorf("%s server %s: %w", operation, name, err)
		}
		return nil
	}
}

// serverName 返回 Server 在错误信息中的名称：优先非空的 String()，否则用类型名。
func serverName(server Server) string {
	if named, ok := server.(fmt.Stringer); ok {
		if name := named.String(); name != "" {
			return name
		}
	}
	return fmt.Sprintf("%T", server)
}

// startError 区分启动失败与停止请求：停止请求打断启动且错误只含取消原因时视为正常退出，返回 nil。
func startError(runCtx context.Context, stage string, err error) error {
	if cause := runCtx.Err(); cause != nil && onlyStopped(err, cause) {
		return nil
	}
	return fmt.Errorf("%s: %w", stage, err)
}

// onlyStopped 报告 err 的每个分支是否都只是 context.Canceled 或 cause；含任一真实失败即返回 false。
func onlyStopped(err, cause error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, branch := range joined.Unwrap() {
			if !onlyStopped(branch, cause) {
				return false
			}
		}
		return true
	}
	return errors.Is(err, context.Canceled) || errors.Is(err, cause)
}

// keepHooks 复制并过滤 nil 钩子。
func keepHooks(hooks []lifecycle.Hook) lifecycle.Hooks {
	return slices.DeleteFunc(slices.Clone(hooks), func(hook lifecycle.Hook) bool { return hook == nil })
}

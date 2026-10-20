# lifecycle

进程退出时的分阶段清理钩子。框架无关：框架管信号时在停止路径调用 `Cleanup(ctx)`，没有框架时用 `Wait()`。

核心能力由 `Lifecycle` 实例承载；包级函数是便利入口，全部作用于 `Default()` 返回的进程级实例。业务代码注册全局资源直接用包级函数；启动框架、测试需要独立退出队列时用 `New()`。

## 安装

```bash
go get github.com/zhuud/boot/lifecycle
```

## API

```go
const DefaultTimeout = 30 * time.Second
var DefaultSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM}

type Hook func(context.Context) error          // Cleanup 调用时 ctx 带截止时间；单独 Run 不另加超时
func (hook Hook) Call(ctx context.Context) error // 调用钩子，panic 转为 error
type Hooks []Hook
func (h Hooks) Run(ctx context.Context) error     // 按顺序逐个调用；启动前看 ctx。与 ctx 竞速，结束后不再等待；返回已完成钩子的错误，不含 ctx.Err()
func (h Hooks) RunLIFO(ctx context.Context) error // 倒序 Run，后注册的先停
func (h Hooks) RunAsync(ctx context.Context) (wait func(context.Context) error) // 立即全部启动，不看 ctx 是否已结束；wait 才收集，结束后不再等待，未完成的记为 nil

type Lifecycle struct{ ... }            // 必须用 New 创建；不得复制
func New(options ...Option) *Lifecycle
func WithTimeout(d time.Duration) Option    // 清理预算：钩子 ctx 到期后 Cleanup 放弃等待；默认 DefaultTimeout；非正忽略，保留当前值
func WithPhaseDelay(d time.Duration) Option // 相邻非空阶段间隔；默认 2.5s；非正禁用，并覆盖先前的正数
func Default() *Lifecycle               // 进程级实例，包级函数作用于它
func SetDefault(lifecycle *Lifecycle)   // nil 忽略。被替换的是占位实例且尚未开始 Cleanup 时，其上的钩子迁入

func (l *Lifecycle) Register(hook Hook, options ...HookOption)       // nil hook 忽略
func (l *Lifecycle) RegisterCloser(closer io.Closer, options ...HookOption) // nil closer 忽略
func (l *Lifecycle) Cleanup(ctx context.Context) error            // 钩子只跑一次；重复调用等待并返回同一个 error
func (l *Lifecycle) Wait(sigs ...os.Signal) error                 // 空参数用 DefaultSignals，传入则整组替换。等到信号或别处 Cleanup 返回后，用 Background 执行 Cleanup
func (l *Lifecycle) Done() <-chan struct{}                        // Cleanup 返回后关闭：协调器已返回，不是资源已释放

func Drain() HookOption                 // 放入 Drain 阶段（停流量）；默认同步 LIFO
func Async() HookOption                 // 与同阶段的其他异步钩子、以及同步 LIFO 重叠执行

// 包级便利入口，与同名方法一一对应，作用于 Default()
func Register / RegisterCloser / Cleanup / Wait / Done
```

## 用法

### 注册钩子

```go
lifecycle.Register(httpServer.Stop, lifecycle.Drain(), lifecycle.Async()) // Stop(ctx) 就是 Hook
lifecycle.Register(grpcServer.Stop, lifecycle.Drain(), lifecycle.Async())
lifecycle.RegisterCloser(db)                 // Cleanup 阶段，同步 LIFO
lifecycle.Register(flush, lifecycle.Async()) // Cleanup 阶段，并行
```

默认阶段是 Cleanup。`Drain()` 放到停流量阶段。`Async()` 的钩子在所属阶段一开始就启动，和同阶段的同步 LIFO 重叠跑；同步链返回后才收集异步结果。钩子应在 `ctx` 结束前返回。`io.Closer` 拿不到 ctx，超时只能靠放弃等待兜底。

### 独立进程

```go
func main() {
	lifecycle.SetDefault(lifecycle.New(lifecycle.WithTimeout(20 * time.Second)))
	lifecycle.RegisterCloser(db)

	if err := lifecycle.Wait(); err != nil {
		slog.Error("cleanup", "error", err)
		os.Exit(1)
	}
}
```

`Wait()` 不传信号时等待 `DefaultSignals`（`SIGINT`、`SIGTERM`）。传入的信号整组替换默认值。它阻塞到收到信号，或别处的 `Cleanup` 已返回，然后用 `context.Background()` 执行 `Cleanup` 并返回其错误。信号不取消清理，预算只由 `WithTimeout` 决定。程序内主动退出直接调用 `Cleanup(ctx)`，`Wait` 会随之返回同一个 error。

`Done` 随 `Cleanup` 返回关闭，只表示协调器已经返回。放弃等待时后台钩子可能还在跑，**不能**把 `Done` 当成“资源已释放、可以安全退出或复用”的信号。

### 框架托管

框架负责信号时不要调用 `Wait`，在停止路径里调用 `Cleanup(ctx)`。钩子 ctx 取调用方截止时间与 `WithTimeout` 中更早的一个。调用方 ctx 没有截止时间时，只有 `WithTimeout` 生效。

本模块的进程入口是 [app](../app/README.md)：`New` 把 `StopTimeout` 映射成 `WithTimeout`，`Run` 在停止触发后调用一次 `Cleanup`。用了 App 就不要再 `Wait`，也不要自己 `New` 或 `SetDefault`。

Kratos 的 `BeforeStop` 拿不到 `StopTimeout`。那份超时只包住 `server.Stop`，`BeforeStop` 又在 server 停止之前运行。把 `lifecycle.Cleanup` 放进 `BeforeStop` 会再占一份预算，并打乱停止顺序。

### 独立实例

```go
l := lifecycle.New(lifecycle.WithTimeout(10 * time.Second))
l.Register(server.Stop, lifecycle.Drain())
l.RegisterCloser(db)
err := l.Wait()
```

钩子对一个 `Lifecycle` 只执行一次，对应一次进程或实例退出。再次调用 `Cleanup` 会等待这一次结束并返回同一个 error。多个实例互不影响；测试中每个用例可以 `New()` 一个实例并行运行。

## Cleanup 顺序

```text
hookCtx = min(调用方截止, WithTimeout)；调用方没有截止时间时就是 WithTimeout
Drain：启动全部 async，同时跑 sync LIFO，然后收集 async
  ↓ 上一阶段和本阶段都非空：等待 phaseDelay（默认 2.5s）
Cleanup：同样是 async 与 sync LIFO 重叠，然后收集 async
  ↓
close(Done)；协调器返回。被放弃的钩子可能仍在后台运行
```

- 空阶段跳过，也不产生 `phaseDelay`。
- 同步钩子按注册顺序存储，执行时反向遍历（LIFO）。`Run` 每次启动前看 ctx，已结束就不再启动后面的同步钩子。
- 异步钩子在进入该阶段时全部启动，即使此时 ctx 已经结束。它们和同阶段同步 LIFO 重叠；同步链返回后才 `wait`。ctx 结束则不再等待，未返回的留在后台，错误不计入。已经写进结果 channel 的错误仍会计入。
- ctx 在进入阶段时已经结束，或在该阶段执行过程中结束：这一阶段收尾后停止，后续阶段不进入。
- ctx 在 `phaseDelay` 期间结束：间隔立即结束，下一阶段仍进入，并适用上一条（异步钩子会启动，同步钩子不会）。

## 超时模型

放弃等待的方式和 `uber-go/fx` 的 `Lifecycle.Stop` 一样：ctx 结束就不再等正在运行的钩子。阶段和 `phaseDelay` 按上一节执行，这两点是本包自己的规则。

`Cleanup` 的返回值是已完成钩子的错误，加上 `lifecycle cleanup abandoned: <ctx.Err()>`。`errors.Is` 能识别原来的 `ctx.Err()`。`Hooks.Run` / `RunAsync` 不附加这句；它们在放弃等待时把未完成的结果记为 nil。

未返回的钩子留在后台。进程是否退出由 `main` 决定，本包不调用 `os.Exit`。卡死的清理最终由 k8s / systemd 的 SIGKILL 兜底。

```text
t0                              调用方截止与 WithTimeout 的较早者
Cleanup 开始                     返回已完成钩子的错误 + abandoned
```

## 行为边界

| 场景 | 行为 |
|------|------|
| 并发 / 重复 `Cleanup` | `sync.Once` 只跑一次；其余等待并返回相同 error |
| Cleanup 开始后的 `Register` | 以 `context.Background()` 立即异步执行，不再入队；错误丢弃。这个 ctx 没有截止时间 |
| hook panic | 转为 error，不影响其他 hook |
| 多 hook 错误 | `errors.Join` 聚合返回。同一阶段里先是同步 LIFO 的错误，再是异步钩子按完成顺序的错误 |
| `Cleanup(nil)` | 视为 `context.Background()`，仍套 `WithTimeout` |
| nil hook / nil closer / nil Option / `SetDefault(nil)` | 忽略 |
| `WithTimeout` 非正数 | 忽略本次设置，保留当前值；初始默认 30s。清理始终有上限 |
| `WithPhaseDelay` 非正数 | 禁用间隔，并覆盖先前设过的正数 |
| ctx 在阶段执行中结束 | 不再等待当前钩子，不再启动剩余同步钩子，后续阶段不进入。返回已完成钩子的错误 + abandoned，并关闭 `Done` |
| ctx 在 `phaseDelay` 中结束 | 间隔立即结束并进入下一阶段：异步钩子启动，同步钩子不启动，然后同样返回 abandoned 并关闭 `Done` |
| 零值 Lifecycle | 不能用，必须 `New` |
| 多个实例 | 注册队列、`Cleanup` 状态、`Done`、预算互相独立 |
| `SetDefault` 替换占位实例 | 只迁移进程初始占位实例上、尚未开始 Cleanup 的钩子。迁入视为此刻 `Register`，这些钩子之间的相对顺序不变；同阶段同步钩子因此排在目标实例已有同步钩子之后，LIFO 下先执行。占位实例已经开始 Cleanup 则不迁移 |
| `SetDefault` 替换其他实例 | 只切换 `Default()` 的指向，不迁移；钩子留在原实例 |

## 文件

```text
lifecycle.go               # Option、New/Default、Register、Cleanup、Wait/Done
hook.go                    # Hook/Hooks：Call、Run、RunLIFO、RunAsync
hook_test.go
lifecycle_test.go
signal_unix_test.go        # Wait 子进程信号测试（//go:build unix）
lifecycle_bench_test.go
example_test.go
```

## 测试

```bash
go test ./lifecycle
go test -race ./lifecycle
go test -bench=. -benchmem ./lifecycle
```

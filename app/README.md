# app

`app` 协调常驻进程的一次运行：执行启动钩子、并发启动 Server、等待就绪、阻塞到停止请求，再按「摘流 → 等待 → 停服务 → 释放资源」的顺序优雅退出。调用方负责实现 Server、决定进程模型（serve / consume / cron）和退出码；本包不加载配置，不调用 `os.Exit`。

```bash
go get github.com/zhuud/boot/app
```

Go 版本见 [go.mod](../go.mod)。

## 快速接入

### 用 Cobra 子命令启动

root 命令只做骨架，常驻子命令用 `RunE` 构造 App。root 的名称和版本自动作为应用名和版本，`build` 返回的 Option 可以覆盖。

```go
root := app.NewCommand(app.CommandConfig{
	Name: "orders", Version: "1.0.0",
	Commands: []*cobra.Command{
		{Use: "serve", RunE: app.RunE(func(*cobra.Command, []string) ([]app.Option, error) {
			config, err := loadConfig() // 只在叶子命令加载，help / completion 不触碰配置
			if err != nil {
				return nil, err
			}
			return []app.Option{
				app.WithServers(newHTTPServer(config.HTTP), newGRPCServer(config.GRPC)),
				app.WithAfterStart(register),  // 全部就绪后注册服务发现
				app.WithBeforeStop(deregister), // 摘流时注销
				app.WithDrainDelay(5 * time.Second),
			}, nil
		})},
	},
})
if err := root.ExecuteContext(ctx); err != nil {
	os.Exit(1) // 退出码由 main 决定
}
```

### 直接创建实例

不用 Cobra 时直接 `New(...).Run(ctx)`。`New` 会把实例的 Lifecycle 设为进程级 `lifecycle.Default()`：此前经 `lifecycle.Register` 登记的启动期钩子迁入本实例，此后的包级注册也由本实例清理。同一进程一般只创建一个 App；测试中多次 `New` 会依次接管 Default。

```go
application := app.New(app.WithName("orders"), app.WithServers(worker))
return application.Run(ctx)
```

### 实现一个 Server

`Start` 阻塞到服务结束；`Stop` 做优雅关闭。实现 `Readier` 后，App 会等它就绪再执行 AfterStart；实现 `fmt.Stringer` 可在错误里显示服务名。

```go
type httpServer struct {
	server *http.Server
	ready  chan struct{} // 构造时创建
}

func (s *httpServer) Start(ctx context.Context) error {
	listener, err := net.Listen("tcp", s.server.Addr)
	if err != nil {
		return err
	}
	close(s.ready)
	if err := s.server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil // 已关闭属于正常结束，由实现自行转换
}

func (s *httpServer) Stop(ctx context.Context) error { return s.server.Shutdown(ctx) }
func (s *httpServer) Ready() <-chan struct{}         { return s.ready }
func (s *httpServer) String() string                 { return "http" }
```

只需要函数时用 `app.ServerFuncs{Name: "worker", StartFunc: ..., StopFunc: ...}`；没有 `StopFunc` 的服务只能靠 Start 的 ctx 取消退出。

## 核心 API 速查

| 要做什么 | 选哪个 API |
|---|---|
| 应用信息 | `WithId`（默认随机 UUID）、`WithName`（默认 `app`）、`WithVersion`、`WithEndpoints`、`WithMetadata`。Run 传给钩子和 Server 的 ctx 都携带它，用 `FromContext` 读取副本。 |
| 托管服务 | `WithServers` 追加 Server。Start 并发派发；Stop 在停止时并发调用，不保证顺序。服务之间有依赖时，把被依赖的资源放到 `Lifecycle()` 上，而不是作为另一个 Server。 |
| 启动钩子 | `WithBeforeStart` 在 Server 之前执行，适合迁移、预热；`WithAfterStart` 在全部 Readier 就绪后执行，适合注册服务发现。二者都按追加顺序串行，任一失败即中止启动。 |
| 停止钩子 | `WithBeforeStop` 在摘流阶段执行，适合注销；`WithAfterStop` 最后执行，适合刷日志、上报。只要进入清理就会执行，包括启动失败。 |
| 资源释放 | `Lifecycle().Register` / `RegisterCloser`，或包级 `lifecycle.Register`。在 Server 停止之后、AfterStop 之前按注册逆序执行，详见 [lifecycle](../lifecycle/README.md)。 |
| 预算 | `WithStartTimeout` 限制 BeforeStart + 等待就绪 + AfterStart，默认不限制；`WithStopTimeout` 限制整个清理，默认 30 秒；`WithDrainDelay` 是摘流后、停服务前的等待，默认 0，计入停止预算。 |
| 信号 | 默认 SIGINT、SIGTERM。`WithSignals` 首次调用替换默认值，之后累加；只写 `WithSignals()` 表示不监听，嵌入其他进程或测试时使用。 |
| 触发停止 | `Stop()` 只发出请求、立即返回；`Run` 的返回值才是结果。Run 之前调用 Stop 会跳过全部启动步骤。 |
| 就绪探针 | `Ready()` 在启动全部完成后为 true，停止请求一到立即回到 false，之后不会再变 true。 |

## 一次运行如何执行

1. **检查。** 未用 `New` 创建返回错误；第二次 Run 返回 `ErrAlreadyRun`；Lifecycle 已被清理返回 `ErrCleanedUp`。
2. **准备。** 把 Info 注入 ctx，开始监听信号。
3. **BeforeStart。** 在启动预算内串行执行。
4. **启动 Server。** 先在 Lifecycle 登记统一的 Server 停止钩子，再并发派发每个 Start。外部并发清理时，要么由该钩子停止全部 Server，要么一个都不启动。
5. **等待就绪。** 依次等待实现了 `Readier` 的 Server；未实现的不等待，也不保证已在监听。
6. **AfterStart。** 在启动预算内串行执行，随后 `Ready()` 变为 true。
7. **运行。** 阻塞到停止请求，然后执行一次清理并返回聚合错误。

**停止请求**包括：父 ctx 结束、收到信号、调用 `Stop`、任一 Server 的 Start 返回、外部直接调用 `Lifecycle().Cleanup`。停止请求打断启动属于正常退出，不计为错误；超出启动预算返回带阶段名、包含 `context.DeadlineExceeded` 的错误。

**启动钩子的 ctx** 在停止请求或启动超时时取消。取消后 Run 不再等待仍在执行的钩子，直接进入清理，迟到的结果被丢弃，所以钩子必须响应取消。需要随应用存活的后台任务应作为 Server，而不是在启动钩子里用这个 ctx 起协程。

## 一次清理如何执行

清理由 Lifecycle 执行一次，总时长受 `WithStopTimeout` 约束。父 ctx 的取消只请求停止，不会缩短清理。

1. **摘流。** 撤销 `Ready()` 并结束 Run 的等待；执行 BeforeStop 和 Lifecycle 上的 `Drain()` 钩子。
2. **等待摘流。** 等待 `WithDrainDelay`，让负载均衡或注册中心摘除实例。App 就绪过，或配置了 BeforeStop / `Drain()` 钩子时才等待，启动失败不会白等。
3. **停止 Server。** 取消全部 Start 的 ctx，并发调用 Stop，再等待各 Start 返回。
4. **释放资源。** Lifecycle 上的普通钩子按注册逆序执行：BeforeStart 期间登记的数据库等资源晚于 Server 停止释放；`Async()` 钩子与本阶段的串行钩子并行。
5. **AfterStop。** 最后执行。

**错误归类：** Server 在停止请求前返回 nil 记为 `ErrServerExited`；返回错误或 panic 带上 `start server <名称>` 前缀；Stop 失败带 `stop server <名称>` 前缀；停止后 Start 返回的 `context.Canceled` 不计为错误。所有错误合并返回，可用 `errors.Is` 判断。

**超时：** 预算耗尽时放弃等待并在结果中包含 `context.DeadlineExceeded`；仍在运行的 Start、Stop 和钩子留在后台，不会被强制结束。

**信号：** 首个信号触发优雅停止，随后恢复该信号的默认处理。清理卡住时再按一次 Ctrl-C 或再发一次 SIGTERM，进程按系统默认行为立即终止。

### Kubernetes 配置建议

就绪探针直接读 `Ready()`；`WithDrainDelay` 覆盖 Endpoints 摘除的传播时间（常见 5 秒左右）；`WithStopTimeout` 小于 `terminationGracePeriodSeconds`，给摘流等待和服务关闭留足余量，否则进程会在清理完成前被 SIGKILL。

```go
var application *app.App
mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
	if !application.Ready() {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
})
application = app.New(app.WithServers(server), app.WithDrainDelay(5*time.Second), app.WithStopTimeout(25*time.Second))
```

## 设计取舍

- **Server 模型**参照 [Kratos](https://github.com/go-kratos/kratos) 的 `transport.Server`：阻塞 Start + 优雅 Stop，并发启停。
- **任一 Server 退出即停止整个 App**，与 [oklog/run](https://github.com/oklog/run) 的 actor 组语义一致；区别是这里把停止前返回 nil 也当作异常，避免服务悄悄退出后进程仍在“健康”运行。
- **启动预算与就绪等待**参照 [uber-go/fx](https://github.com/uber-go/fx) 的 StartTimeout，以及 Kubernetes 的就绪探针与优雅终止流程；清理统一走 Lifecycle，使外部直接 Cleanup 与 Stop 行为一致。

## 验证

在模块根目录执行 `go test -race ./app`。启动、就绪、超时、停止与错误归类见 [app_test.go](app_test.go)，信号见 [signal_unix_test.go](signal_unix_test.go)，完整运行示例见 [example_test.go](example_test.go)。

# lifecycle

`lifecycle` 在 Go 应用退出时先摘流（停止接收新流量），再释放资源。应用负责监听退出信号并调用 `Cleanup`；本包负责清理顺序、等待时限和错误汇总，不终止进程。

## 安装

```bash
go get github.com/zhuud/boot/lifecycle
```

Go 版本见 [go.mod](../go.mod)。

## 快速接入

### 全局模式：整个进程一起退出

各模块用包级函数注册资源，应用入口统一清理。它们操作同一个 `lifecycle.Default()`，无需先调用 `New`。

```go
// 启动时：db 实现 io.Closer，stopAccepting 的签名为 func(context.Context) error。
lifecycle.RegisterCloser(db)
lifecycle.Register(stopAccepting, lifecycle.Drain())

// 退出时：保留上下文值，但不把退出信号的取消状态或截止时间传给清理流程。
<-shutdownCtx.Done()
return lifecycle.Cleanup(context.WithoutCancel(shutdownCtx))
```

如需自定义全局配置，在启动期用 `SetDefault` 安装新实例，再开放并发注册。首次接管会迁移启动占位实例中尚未冻结的钩子；替换普通实例不会迁移队列。已取得的实例和 `Done()` 通道不会改绑。

### 实例模式：组件或测试独立退出

用 `New` 创建实例并传给持有资源的组件。创建方调用 `owner.Cleanup`，不会影响全局队列。不要使用 `Lifecycle` 的零值或复制已创建的实例。

```go
func run(shutdownCtx context.Context, db *sql.DB, stopAccepting lifecycle.Hook) error {
	owner := lifecycle.New(lifecycle.WithTimeout(10*time.Second), lifecycle.WithPhaseDelay(0))
	owner.RegisterCloser(db)
	owner.Register(stopAccepting, lifecycle.Drain())

	<-shutdownCtx.Done()
	return owner.Cleanup(context.WithoutCancel(shutdownCtx))
}
```

如果已有专用的清理上下文，直接传给 `Cleanup`，保留调用方设置的截止时间。

## 核心 API 速查

| 要做什么 | 选哪个 API |
|---|---|
| 注册清理动作 | 函数用 `Register`，实现 `io.Closer` 的资源用 `RegisterCloser`。队列冻结后，两者都会在后台执行迟到的钩子，不受本次预算约束，错误不计入本次结果。 |
| 确认资源由谁清理 | 用 `owner.TryRegister`。返回 `false` 表示未入队也未执行，由调用方处理。全局模式用 `lifecycle.Default().TryRegister(...)`。 |
| 选择阶段和执行方式 | 默认在资源释放阶段串行执行；`Drain()` 提前到摘流阶段，`Async()` 允许同阶段并行。两者可组合，有依赖的钩子不要并行。 |
| 配置清理预算 | `WithTimeout` 设置总预算，默认 30 秒；`WithPhaseDelay` 设置两个非空阶段之间的间隔，默认 2.5 秒，设为 0 可禁用。阶段间隔计入总预算。 |
| 发起或观察清理 | `Cleanup(ctx)` 发起清理并返回结果；`<-Done()` 只等待结果确定，不触发清理，也不表示成功。两者均有包级和实例入口。 |

## 一次清理如何执行

1. **冻结队列。** 首次 `Cleanup` 取走已注册的钩子。并发或重复调用共享首次结果，后续调用者不能用自己的上下文提前结束等待。
2. **先摘流，再释放资源。** 跳过空阶段。每个非空阶段先派发并行钩子，再按注册逆序执行串行钩子，最后收集并行结果。例如先注册数据库、再注册依赖它的 worker，默认会先停 worker、再关数据库。
3. **汇总结果。** 单个钩子返回错误或 panic 不会打断其他钩子。冻结队列为空或全部钩子成功时返回 `nil`；否则合并错误，可用 `errors.Is` 判断。结果确定后关闭 `Done()`。

**取消与超时：** 调用方取消或预算耗尽时，清理停止派发和等待。如果因此未完成，返回值包含取消原因和已收集的错误；已收齐的成功结果不会改判为超时。停止等待不会中断 `Close()` 或强制钩子退出，迟到的结果也不会改写返回值。

**避免等待自身：** 钩子内不要等待同一实例的 `Done()`，也不要再次调用它的 `Cleanup`。

## 只执行钩子

不需要注册、阶段或全局实例时，可直接执行钩子：

- **单个执行**：`Hook.Run(ctx)` 同步调用；nil 是空操作，panic 转为错误。
- **串行执行**：`Hooks.Run(ctx)` 按顺序执行；`RunLIFO(ctx)` 按逆序执行，不修改原切片。
- **并行执行**：`Hooks.RunAsync(ctx)` 立即派发并返回 `wait`。调用 `wait()` 收集结果；重复或并发等待共享首次结果。空集合也可直接等待。

## 验证与示例

在模块根目录执行 `go test -race ./lifecycle`。阶段顺序、超时和并发清理见[生命周期测试](./lifecycle_test.go)；钩子顺序和取消边界见[钩子测试](./hook_test.go)。

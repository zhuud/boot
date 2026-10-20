# boot

Go 代码规范见 [go-code-style.md](https://github.com/zhuud/rule/blob/master/go-code-style.md)。本库是该规范的实现示例。本库编写约定见 [AGENTS.md](AGENTS.md)。

## 包

| 包 | 说明 |
|----|------|
| [app](app/) | Cobra 子命令 → 应用实例：`Config` 集中配置、并行启动 Server、每实例私有 lifecycle 停止 |
| [config](config/) | 分层配置、占位符解析、类型读取与变更通知 |
| [config/file](config/file/) | 文件与目录配置源，支持原子替换监听 |
| [config/env](config/env/) | 按前缀读取环境变量配置 |
| [lifecycle](lifecycle/) | 进程退出分阶段清理钩子；`Lifecycle` 实例 + 进程级 `Default()` |
| [log](log/) | slog Handler 构建与装饰；打日志用 slog |
| [log/file](log/file/) | 按大小轮转的文件 Writer |
| [log/extractor/otel](log/extractor/otel/) | OpenTelemetry context attrs 抽取 |

## app 速览

```go
import "github.com/zhuud/boot/app"

root := app.NewCommand(app.CommandConfig{
	Name: "orders", Version: "1.0.0",
	Commands: []*cobra.Command{
		{Use: "serve", RunE: app.RunE(func(*cobra.Command, []string) ([]app.Option, error) {
			return []app.Option{app.WithServers(httpServer, grpcServer)}, nil
		})},
		{Use: "cron", RunE: printVersion}, // 一次性命令不创建 App
	},
})
if err := root.ExecuteContext(ctx); err != nil {
	os.Exit(1) // 退出码由 main 决定
}
```

停止顺序 `BeforeStop → Servers 逆序 Stop → Lifecycle() 上注册的资源 → AfterStop`，预算只由 `StopTimeout` 决定。完整说明见 [app/README.md](app/README.md)。

## lifecycle 速览

```go
import "github.com/zhuud/boot/lifecycle"

lifecycle.Register(http.Stop, lifecycle.Drain(), lifecycle.Async()) // Stop(ctx) 即 Hook
lifecycle.RegisterCloser(db)
lifecycle.Register(flush, lifecycle.Async())

// 有 App：框架 stop 钩子里调用，ctx 携带截止时间
err := lifecycle.Cleanup(ctx)

// 无 App：等信号，清理后返回错误；到期放弃等待，由 main 决定 os.Exit
err := lifecycle.Wait()
```

完整说明见 [lifecycle/README.md](lifecycle/README.md)。

## log 速览

```go
import (
	"log/slog"

	"github.com/zhuud/boot/log"
)

log.SetSlogDefault("helloworld", env)
ctx = log.ContextWithAttrs(ctx, slog.String("request_id", id))
slog.InfoContext(ctx, "user created", "user_id", userId)
```

完整说明见 [log/README.md](log/README.md)。

## 本库补充约定

通用命名、错误、并发、测试见 [Go 代码规范](https://github.com/zhuud/rule/blob/master/go-code-style.md)。本库额外固定：

- slog 装饰链（Option 传入顺序无关）：`AttrGroup → Context → Redact → Drop → Sampling → Truncate → ErrorFunc → Base`
- 不暴露 `ReplaceAttr`；source 走 `WithSource`
- `next == nil` 时 `panic("nil log handler")`；功能关闭直接返回 `next`

## 测试

```bash
gofmt -s -w .
go vet ./...
go test ./...
go test -race ./...
go test -bench=. -benchmem ./...
```

CI：gofmt、vet、test、race、golangci-lint，以及 `GOOS=windows` 交叉编译。不比较 benchmark 基线。

# boot

Go 代码规范见 [`/Users/zhuud/Code/rule/rules/style-go.mdc`](/Users/zhuud/Code/rule/rules/style-go.mdc)，没有则读[远程版本](https://github.com/zhuud/rule/blob/master/rules/style-go.mdc)。本库是该规范的实现示例。本库编写约定见 [AGENTS.md](AGENTS.md)。

## 包

| 包 | 说明 |
|----|------|
| [app](app/) | Cobra 子命令 → 应用实例：Option 组合配置、显式 `Run(ctx)`、并发启动 Server、就绪等待、私有 lifecycle 分阶段停止 |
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
			return []app.Option{app.WithServers(httpServer, grpcServer)}, nil // 应用名、版本默认取 root
		})},
		{Use: "cron", RunE: printVersion}, // 一次性命令不创建 App
	},
})
if err := root.ExecuteContext(ctx); err != nil {
	os.Exit(1) // 退出码由 main 决定
}
```

启动顺序 `BeforeStart → 并发 Start → 等待 Readier → AfterStart → Ready()`；停止顺序 `撤销 Ready + BeforeStop → DrainDelay → Servers 并发 Stop → Lifecycle() 上的资源逆序释放 → AfterStop`，总预算由 `StopTimeout` 决定。完整说明见 [app/README.md](app/README.md)。

## lifecycle 速览

```go
import "github.com/zhuud/boot/lifecycle"

lifecycle.Register(http.Stop, lifecycle.Drain(), lifecycle.Async()) // Stop(ctx) 即 Hook
lifecycle.RegisterCloser(db)
lifecycle.Register(flush, lifecycle.Async())

// 使用 App 时由 App 自动清理；独立入口在收到停止请求后传入清理上下文。
err := lifecycle.Cleanup(ctx)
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

## 测试

```bash
gofmt -s -w .
go vet ./...
go test ./...
go test -race ./...
go test -bench=. -benchmem ./...
```

CI：gofmt、vet、test、race、golangci-lint，以及 `GOOS=windows` 交叉编译。不比较 benchmark 基线。

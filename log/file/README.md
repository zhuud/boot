# log/file

`file.NewWriter` 创建按大小轮转的日志文件，返回可用作 `io.WriteCloser` 的 [`*lumberjack.Logger`](https://github.com/natefinch/lumberjack)。调用方提供文件路径，并在最后一次写入后关闭 Writer。

## 安装

```bash
go get github.com/zhuud/boot/log/file
```

## 快速接入

下例创建一个按大小轮转的 Writer，并交给生命周期组件在应用退出时关闭：

```go
import (
	"github.com/zhuud/boot/lifecycle"
	"github.com/zhuud/boot/log/file"
)

writer, err := file.NewWriter(
	"/var/log/app/app.log",
	file.WithMaxSize(100),
	file.WithMaxBackups(7),
	file.WithMaxAge(30),
	file.WithCompress(true),
)
if err != nil {
	return err
}
lifecycle.RegisterCloser(writer)
```

`file.NewWriter` 返回后即可调用 `Write`；持续写入时只创建一次 Writer。若不使用生命周期组件，则由调用方在最后一次写入后调用 `writer.Close()` 并处理错误。

## 轮转与保留策略

| 配置 | 默认值 | 如何选择 |
|------|--------|----------|
| `WithMaxSize(n)` | 100 MB | 单个文件的大小上限，必须大于 0。 |
| `WithMaxBackups(n)` | 0 个 | 限制备份数量；0 表示不按数量删除。 |
| `WithMaxAge(n)` | 0 天 | 限制备份保留天数；0 表示不按时间删除。 |
| `WithCompress(true)` | 关闭 | 对轮转后的备份使用 gzip 压缩。 |
| `WithLocalTime(false)` | 本地时间 | 改用 UTC 生成备份文件名中的时间戳，不影响日志记录的时间格式。 |

同一选项多次设置时，以最后一次为准。备份数量和保留天数不能为负值；两者都为 0 时，不会按数量或时间清理备份。保留策略仅作用于当前文件名前缀的备份。旧版带主机名和 PID 的文件不会自动迁移或清理；整个目录的容量由部署侧管理。

## 文件路径与轮转时机

1. **创建时确定路径。** `NewWriter` 直接使用传入的路径，例如 `app.log` 就写入 `app.log`。多个进程使用同一目录时，应分别配置不同文件名，避免同时轮转同一文件。同一进程内多个调用方写同一路径时，复用同一个 Writer；分别调用 `NewWriter` 不会共享锁或轮转计数。
2. **启动时检查可写性。** `NewWriter` 会校验配置、创建父目录并试打开目标文件。文件名为空、配置越界、目录创建或文件打开失败时，直接返回错误，不必等到第一次写日志才发现。
3. **写入时自动轮转。** 下一次写入会使当前文件超过大小上限时，Writer 先轮转再写入。若单次写入本身就超过上限，写入返回错误，不会拆分记录。

**手动轮转：** 需要立即切换文件时调用 `writer.Rotate()` 并检查返回的错误。它可与 `Write` 并发调用；如需响应 SIGHUP，由应用监听信号，本包不注册信号处理器。

## 验证与延伸阅读

在模块根目录执行：

```bash
go test -race ./log/file
go test -bench=. -benchmem ./log/file
```

更多写入和轮转示例见 [file_test.go](./file_test.go)。

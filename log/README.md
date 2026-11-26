# log

为标准库 `log/slog` 配置输出格式、请求字段、脱敏、截断和采样。用本包构建 Handler，写日志仍用 `slog` 或 `*slog.Logger`。

## 安装

```bash
go get github.com/zhuud/boot/log
```

Go 版本见 [go.mod](../go.mod)。

## 快速接入

**全局 Logger**：应用启动时配置一次，业务代码直接使用标准库。

```go
log.SetSlogDefault("helloworld", env)
ctx = log.ContextWithAttrs(ctx, slog.String("request_id", id))
slog.InfoContext(ctx, "user created", "user_id", id)
```

**全局日志写入文件**：将上例启动时的 `SetSlogDefault` 替换为以下配置。业务代码仍用 `slog.InfoContext`，无需改动。

```go
writer, err := file.NewWriter("/var/log/app/app.log", file.WithMaxBackups(7))
if err != nil {
	return err
}
lifecycle.RegisterCloser(writer)
log.SetSlogDefault("helloworld", env, log.WithWriter(writer))
```

`file` 和 `lifecycle` 分别来自 `github.com/zhuud/boot/log/file` 和 `github.com/zhuud/boot/lifecycle`。应用退出时调用 `lifecycle.Cleanup` 关闭 Writer；实际文件名和轮转策略见 [log/file](./file/README.md)。

`SetSlogDefault` 的默认配置如下，可通过追加 Option 调整：

1. **输出格式**：使用 JSON，启用 `source`。
2. **字段布局**：`service`、`env` 写入根字段，即使为空也保留；本次调用的参数放入 `attrs`。
3. **脱敏**：对 `password`、`token` 脱敏。
4. **截断**：消息、字符串和 `[]byte` 的截断上限为 2048 字节。
5. **采样**：启用 [Warn/Error 采样](#截断与采样)。
6. **Trace**：默认不提取 Trace 字段，需[显式配置提取器](#字段分组与-trace)。

**独立 Logger**：用 `NewHandler` 自行选择功能，不影响全局 Logger。例如按需调整日志级别：

```go
var level slog.LevelVar
logger := slog.New(log.NewHandler(
	log.WithWriter(os.Stdout),
	log.WithFormat(log.FormatJSON),
	log.WithLevel(&level),
))
level.Set(slog.LevelDebug) // 对同一 Logger 立即生效
logger.Debug("worker started")
```

独立 Handler 默认不输出 `source`，用 `WithSource(true)` 开启。`NewHandler` 不返回 error；未知格式回退为 Text，`WithWriter(nil)` 会 panic。要丢弃所有日志，请用 `slog.DiscardHandler`。

## API 速查

| 用途 | API |
|------|-----|
| 创建 Logger 的 Handler / 配置全局 Logger | `NewHandler` / `SetSlogDefault` |
| 输出目标、格式、最低级别、源码位置 | `WithWriter`、`WithFormat`、`WithLevel`、`WithSource` |
| 保存、读取和提取请求字段 | `ContextWithAttrs`、`AttrsFromContext`、`WithContextExtractor` |
| 调用参数分组 | `WithAttrGroup` |
| 脱敏、过滤、截断 | `WithRedactKey`、`WithDropFunc`、`WithTruncate` |
| Warn/Error 采样 | `WithSampling`、`SamplingConfig` |
| 编码或写出错误回调 | `WithErrorFunc` |

## 一条日志的处理顺序

调用参数分组 → 提取 Context 字段 → 脱敏 → 过滤 → 采样 → 截断 → 观测输出错误 → 编码与写出。传入 Option 的顺序不会改变这条处理链。

### 字段、分组与 Trace

- `WithAttrGroup("attrs")` 只包装本次调用的参数。`time`、`level`、`msg`、`source`、`logger.With(...)` 绑定的字段和 Context 字段不受它影响。
- `log.truncated`、`log.suppressed` 是保留字段，业务不要写入同名属性。它们通常在根上；`Logger.WithGroup` 会改变它们的位置。只想嵌套单个字段时，用 `slog.Group(...)`。
- `ContextWithAttrs` 和 `AttrsFromContext` 浅拷贝属性切片，不复制属性引用的 map、slice 或指针。传入 nil Context 时使用 `context.Background()`。
- 同名字段不去重，不要依赖 JSON 解析器选择其中一个值。

要写入 Trace ID 和 Span ID，配置 `github.com/zhuud/boot/log/extractor/otel` 的提取器，并使用携带请求上下文的日志方法：

```go
log.SetSlogDefault("helloworld", env, log.WithContextExtractor(otel.TraceAttrsFromContext))
slog.InfoContext(ctx, "request handled")
```

### 脱敏与过滤

1. **先脱敏**：`WithRedactKey` 匹配叶子键或点分路径；多次配置累加，空键忽略。
2. **再过滤**：`WithDropFunc` 接收脱敏后的记录，返回 `true` 即丢弃。它看不到 `logger.With(...)` 预绑定的字段。

过滤函数须轻量、并发安全且不阻塞。多次配置时以最后一次为准，传 `nil` 可禁用过滤。

```go
logger := slog.New(log.NewHandler(
	log.WithRedactKey("password", "user.token"),
	log.WithDropFunc(func(_ context.Context, r slog.Record) bool { return r.Message == "health check" }),
))
```

本包不暴露 `ReplaceAttr`，避免编码时改写已脱敏或截断的值。需要自定义内建字段名或时间格式时，直接使用标准库 Handler。

### 截断与采样

`WithTruncate(n)` 按字节限制消息、字符串和 `[]byte`，不截断 UTF-8 字符。发生截断时记录 `log.truncated=true`。

`NewHandler` 默认不采样；`SetSlogDefault` 默认按以下规则采样：

1. **范围**：只处理级别恰为 Warn 或 Error 的记录，按级别和消息计数。
2. **放行**：每秒前 1000 条全部输出，之后每 100 条输出一条。用 `WithSampling` 调整窗口（`Interval`）、全放行条数（`Initial`）和后续间隔（`Thereafter`）。`Thereafter` 为 0 时，窗口内剩余记录全部丢弃。
3. **查看抑制数**：后续放行的记录通过 `log.suppressed` 报告跳过的条数。并发时可能延至下一条放行记录报告，不会重复计数。

容量：启用采样的每个 Handler 约占 768 KiB。Warn、Error 各使用 16384 个哈希桶；同级别的消息发生碰撞时共享计数。

### 输出错误

`slog.Logger` 不返回写出错误。需要告警或计数时，配置 `WithErrorFunc`：

```go
log.WithErrorFunc(func(ctx context.Context, record slog.Record, err error) {
	metrics.IncLogWriteErrors()
})
```

- **观测范围**：底层编码、写出错误及底层 Handler 的 panic。即使不配置回调，底层 panic 也会恢复并转为带堆栈的 error。
- **保护边界**：不捕获外层装饰器或回调自身的 panic。普通 Error 级别日志不会自动附加堆栈。
- **回调约束**：收到的是已处理的记录，回调可能并发执行。不要用同一 Logger 记录回调错误，以免递归。

## 多路输出与文件轮转

### 全局 Logger：按等级分文件

启动时调用 `SetSlogDefaultWithMulti`，业务代码照常使用 `slog`。示例以 Warn 为界，每条记录只写一个文件：

- `info.log`：接收 Debug 到 Warn 之间的记录，不含 Warn。
- `error.log`：接收 Warn 及以上的记录。

```go
func setupLogging(dir, env string) error {
	infoWriter, err := file.NewWriter(filepath.Join(dir, "info.log"), file.WithMaxBackups(7))
	if err != nil {
		return err
	}
	errorWriter, err := file.NewWriter(filepath.Join(dir, "error.log"), file.WithMaxBackups(7))
	if err != nil {
		return errors.Join(err, infoWriter.Close())
	}
	lifecycle.RegisterCloser(infoWriter)
	lifecycle.RegisterCloser(errorWriter)
	log.SetSlogDefaultWithMulti("orders", env,
		[]log.Option{
			log.WithWriter(infoWriter), log.WithLevel(slog.LevelDebug),
			log.WithDropFunc(func(_ context.Context, r slog.Record) bool { return r.Level >= slog.LevelWarn }),
		},
		[]log.Option{log.WithWriter(errorWriter), log.WithLevel(slog.LevelWarn)},
	)
	return nil
}
```

- **分流**：`WithLevel` 只设下限。去掉第一路的 `WithDropFunc`，Warn 及以上就会同时写入两份文件。
- **默认配置**：每组 `[]log.Option` 独立继承脱敏、截断和采样策略。要保留每条错误，请在错误分支关闭采样。
- **输出组数**：不传组等价于 `SetSlogDefault(service, env)`；一组直接使用单路配置，两组及以上才组合。

### 独立 Logger：同时写控制台和文件

用 `slog.NewMultiHandler`（Go 1.26+）组合两个 Handler：控制台输出文本，轮转文件输出 JSON，不改变全局 Logger。

```go
writer, err := file.NewWriter("/var/log/app/app.log", file.WithMaxSize(100), file.WithMaxBackups(7))
if err != nil {
	return err
}
lifecycle.RegisterCloser(writer) // 应用退出时关闭文件
logger := slog.New(slog.NewMultiHandler(
	log.NewHandler(log.WithWriter(os.Stdout)),
	log.NewHandler(log.WithWriter(writer), log.WithFormat(log.FormatJSON)),
))
```

### 文件轮转与关闭

- **轮转**：Writer 按大小自动轮转。需要响应 SIGHUP 时，由应用监听信号并调用 `writer.Rotate()`；它可与 `Write` 并发执行。配置见 [log/file](./file/README.md)。
- **关闭**：应用退出时，在最后一次写日志后关闭 Writer。示例使用 [lifecycle](../lifecycle/README.md) 统一清理。

## 验证与延伸阅读

在模块根目录执行：

```bash
go test -race ./log/...
go test -bench=. -benchmem ./log ./log/file ./log/extractor/otel
```

标准库 Logger、Record、Attr、Handler 的职责与性能取舍见 [SLOG.md](SLOG.md)。

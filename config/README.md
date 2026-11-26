# config

提供与 Kratos config 对应的分层加载、递归合并、占位符解析、类型转换、结构体/Protobuf 扫描和变更观察能力。包含 `file` 与 `env` 两种配置源，核心实现不依赖 Kratos。

## 使用

```go
source, err := file.NewSource("./config.yaml")
if err != nil {
    return err
}
settings := config.New(
    config.WithSource(source, env.NewSource("APP_")),
    config.WithResolveActualTypes(true),
)
defer func() {
    if err := settings.Close(); err != nil {
        slog.Error("Close config", "error", err)
    }
}()
if err := settings.Load(ctx); err != nil {
    return err
}
port, err := config.Read[int](settings, "server.port")
if err != nil {
    return err
}
```

对应配置：

```yaml
server:
  host: ${HOST:127.0.0.1}
  port: ${PORT:8080}
  address: "${server.host}:${server.port}"
  timeout: 500ms
```

`APP_PORT=9000` 会由环境源去掉 `APP_`，使 `${PORT:8080}` 解析为 `9000`。环境键保留大小写，下划线不会自动变成点分路径。无格式的 `KeyValue{Key: "server.port", Value: []byte("9000")}` 则直接设置嵌套键。

`settings.Scan(&target)` 扫描整棵配置树，`settings.Value("server").Scan(&target)` 扫描局部。使用 JSON 字段标签；Protobuf 使用 `protojson` 并忽略未知字段。`config.Read[T]` 支持布尔、有符号整数、浮点数、字符串、`time.Duration` 及对应具名类型，结构体等类型走 Scan。`Value` 也提供 `Bool`、`Int`、`Float`、`String`、`Duration`、`Slice`、`Map`、`Load`、`Store`。

## 合并与解析

- 多次 `WithSource` 累加来源。首次加载按声明顺序合并，后面的同名叶子覆盖前面的。
- 对象递归合并，数组整体替换，标量及类型冲突直接覆盖；`null` 是合法配置值。
- 后续监听返回**增量**，按到达顺序应用。省略的键保留原值；低优先级来源的后续增量也能覆盖初始高优先级来源。
- 内置解码 JSON、YAML/YML 以及无格式的点分路径文本。其他格式用 `WithDecoder`，合并与解析可分别通过 `WithMergeFunc`、`WithResolver` 扩展。
- `${key}`、`${nested.key}`、`${key:default}` 支持嵌套对象和任意层数组。缺失且无默认值时得到空字符串；存在的空字符串不使用默认值；`$KEY` 保持原文。
- 占位符支持链式依赖，循环或无法转换成文本的引用返回错误。每次从保留的原始模板重新解析，因此依赖值变更会更新引用它的键。
- 默认保留字符串。`WithResolveActualTypes(true)` 只对完整占位符推断 bool、int64、float64；带双引号的替换值保持字符串，混合文本完整保留。
- 回调选项最后一次生效，`nil` 恢复默认实现；要禁用解析，传入直接返回 nil 的 Resolver。

## 监听与生命周期

```go
handle := settings.Value("server.port")
err := settings.Watch("server.port", func(key string, value *config.Value) {
    port, err := value.Int()
    if err != nil {
        slog.Error("Read updated port", "error", err)
        return
    }
    slog.Info("Port changed", "key", key, "port", port)
})
```

`Value` 返回已存在键的活动句柄，成功更新会刷新句柄，包括类型变化与 null。`Watch` 不立即触发，同一键最后一次注册生效，传 nil 取消；只对实际变化通知。回调得到该次更新的独立快照，可重入 `Value`、`Scan`、`Watch`。键的父对象被标量覆盖后，原子键的句柄及通知会返回 `ErrNotFound`；不存在与 null 可通过 Scan 的错误区分。

所有批次由单个协程顺序处理，通知同步执行，慢回调会阻塞后续更新。回调必须返回，且不得同步调用 `Load`、`Close`。`Close` 先取消后台任务、停止所有监听器，再等待任务和回调退出；关闭错误通过 `errors.Join` 返回，重复关闭返回相同结果。关闭后还能读取最后成功发布的配置。

首次加载及每个增量都是一次事务：任一步解码、合并或解析失败，整批不发布。首次失败释放所有已创建监听器，允许重试；重复成功加载不会启动重复监听。后台失败通过 `WithErrorFunc` 处理，默认写入 slog；监听错误有可取消的退避，后续有效更新可恢复。

`Load(ctx)` 的 Context 仅管理首次加载，后台监听由 `Close` 管理。自定义 Source 的 `Load(ctx)` / `Watch(ctx)` 应遵守取消；Watcher 的 `Next(ctx)` 必须阻塞等待变化，`Stop()` 必须幂等并解除 Next 阻塞。实例管理所有由它创建的监听器。

配置数据以不可变快照发布；输入和输出的 map、slice、bytes 在边界复制。`Value.Store` 只替换该句柄，不写回配置树或来源，也不通知观察者；下一次配置发布可以覆盖它。自定义 Decoder/Resolver/Merge 不得在返回后修改传入的数据，配置树应无环，使用标准 map/slice/标量类型；自定义对象须保持不可变。

## 文件与环境变量

`file.NewSource(path)` 固定绝对路径，拒绝空路径。目录按文件名字典序读取直接子文件，忽略隐藏文件与子目录。文件扩展名作为格式名，大小写不敏感。监听支持普通写入、创建、文件原子替换以及整个配置目录的重新创建；删除文件不会删除已经合并的键。文件写入有短暂等待窗口，但不保证非原子多次写入的完整性；解码失败保留上次有效配置，推荐写临时文件再 rename。

`env.NewSource(prefixes...)` 按第一个匹配前缀筛选，去掉前缀及随后的一个下划线；不传前缀则读取全部环境变量。值内的等号会保留。环境源加载后不主动刷新，其静态监听器只等待取消或停止。

## 与 Kratos 的 API 差异

| Kratos | boot |
|---|---|
| Config、Value 接口 | `*Config`、`*Value` 具体类型；Source、Watcher 由消费方定义 |
| `Load()` | `Load(ctx)` |
| Source `Load()` / `Watch()` | `Load(ctx)` / `Watch(ctx)` |
| Watcher `Next()` | `Next(ctx)`；`Stop()` 保留 |
| `Get[T]` | `Read[T]` |
| `file.NewSource(path)` 返回接口 | 返回 `(*file.Source, error)` |
| `env.NewWatcher()` 返回接口和 error | 返回 `*env.Watcher` |
| 重复 WithSource 替换来源 | 累加来源 |
| Value 使用 atomic.Value、限制更新类型 | 允许 null、类型变化，集合返回副本 |
| 解析后覆盖原模板 | 保留模板，依赖变化时重新解析 |

原实现为配置 map 注册的 XML、二进制 Protobuf codec 无法提供通用的对象解码；本包不引入全局 codec 注册或副作用导入，按数据协议使用 `WithDecoder` 扩展。Protobuf 目标扫描保持支持。内部 Reader 收入实现，不暴露无独立用途的接口。

## 验证

```sh
go test ./config/...
go test -race ./config/...
go test -run '^$' -bench . -benchmem ./config
```

测试覆盖加载失败清理、关闭等待、错误链、增量回滚、依赖重算、类型变化、对象所有权、多个来源并发更新及文件替换。基准包括数值读取、缓存命中、泛型读取和完整更新流水线；本次为新增包的初始基准，尚无历史性能基线。

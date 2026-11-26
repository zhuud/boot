package log

import (
	"log/slog"
	"time"
)

// SetSlogDefault 按推荐默认组装 Logger，并设为 slog 包级默认。
//
// 默认配置：JSON、source、attrs 分组、password/token 脱敏、2048 字节截断、Warn/Error 采样，
// 以及根级 service/env 字段。Trace 不默认提取，写出错误可用 [WithErrorFunc] 观测。
// options 在默认配置之后应用：标量以后者为准，集合累加。
func SetSlogDefault(service, env string, options ...Option) {
	slog.SetDefault(slog.New(newDefaultHandler(options)).With("service", service, "env", env))
}

// SetSlogDefaultWithMulti 按输出组组装并设置默认 Logger。
// 每组 Option 配置一路 Handler，并继承 [SetSlogDefault] 的默认配置；多路同时匹配时分别写入。
// 零组使用默认配置，一组直接使用该组配置；Writer 的创建和关闭由调用方负责。
func SetSlogDefaultWithMulti(service, env string, outputs ...[]Option) {
	switch len(outputs) {
	case 0:
		SetSlogDefault(service, env)
		return
	case 1:
		SetSlogDefault(service, env, outputs[0]...)
		return
	}
	handlers := make([]slog.Handler, 0, len(outputs))
	for _, options := range outputs {
		handlers = append(handlers, newDefaultHandler(options))
	}
	slog.SetDefault(slog.New(slog.NewMultiHandler(handlers...)).With("service", service, "env", env))
}

// newDefaultHandler 先应用推荐配置，再应用当前输出的选项。
func newDefaultHandler(options []Option) slog.Handler {
	defaultOptions := []Option{
		WithFormat(FormatJSON),
		WithSource(true),
		WithAttrGroup("attrs"),
		WithRedactKey("password", "token"),
		WithTruncate(2048),
		WithSampling(SamplingConfig{
			Interval:   time.Second,
			Initial:    1000,
			Thereafter: 100,
		}),
	}
	return NewHandler(append(defaultOptions, options...)...)
}

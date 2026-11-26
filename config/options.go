package config

import "reflect"

// Decoder 将配置源数据解码到独立的对象；不得在返回后继续修改 target。
// 支持 map[string]any、map[any]any、[]any、[]byte 和标量组成的无环配置树。
type Decoder func(source *KeyValue, target map[string]any) error

// Resolver 原地解析一份独立的配置树，错误会使整个更新批次回滚。
// 不得在返回后继续修改 values。
type Resolver func(values map[string]any) error

// Merge 将 source 合并到 destination；destination 为 *map[string]any。
// 不得在返回后继续修改参数。默认递归合并对象，覆盖其他值。
type Merge func(destination, source any) error

// ErrorFunc 同步处理后台监听、解码或解析错误；不得调用 Config.Close。
type ErrorFunc func(err error)

// Option 配置 New；nil Option 被忽略。
type Option func(*configOptions)

type configOptions struct {
	sources   []Source
	decoder   Decoder
	resolver  Resolver
	merge     Merge
	errorFunc ErrorFunc
}

// WithSource 追加配置源，多次调用累加，nil 来源被忽略。
// 首次加载按声明顺序合并；之后按增量到达顺序合并。
func WithSource(sources ...Source) Option {
	sources = append([]Source(nil), sources...)
	return func(options *configOptions) {
		for _, source := range sources {
			if !isNil(source) {
				options.sources = append(options.sources, source)
			}
		}
	}
}

// WithDecoder 设置解码器，最后一次生效；nil 恢复内置 JSON/YAML 解码器。
func WithDecoder(decoder Decoder) Option {
	return func(options *configOptions) { options.decoder = decoder }
}

// WithResolver 设置占位符解析器，最后一次生效；nil 恢复默认解析器。
func WithResolver(resolver Resolver) Option {
	return func(options *configOptions) { options.resolver = resolver }
}

// WithResolveActualTypes 设置完整占位符的类型推断，最后一次生效。
// 默认关闭；开启后可产生 bool、int64、float64，带双引号的值保持字符串。
// 包含普通文本或多个占位符的字符串始终保持字符串。
func WithResolveActualTypes(enabled bool) Option {
	return func(options *configOptions) {
		options.resolver = func(values map[string]any) error { return resolve(values, enabled) }
	}
}

// WithMergeFunc 设置合并策略，最后一次生效；nil 恢复递归合并。
func WithMergeFunc(merge Merge) Option {
	return func(options *configOptions) { options.merge = merge }
}

// WithErrorFunc 设置后台错误处理函数，最后一次生效；nil 使用 slog.ErrorContext。
// 函数同步执行，慢处理会阻塞更新；内置日志不附加原始配置数据。
func WithErrorFunc(errorFunc ErrorFunc) Option {
	return func(options *configOptions) { options.errorFunc = errorFunc }
}

func isNil(value any) bool {
	if value == nil {
		return true
	}
	switch reflect.ValueOf(value).Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflect.ValueOf(value).IsNil()
	default:
		return false
	}
}

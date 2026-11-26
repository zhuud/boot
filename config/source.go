// Package config 提供分层配置、占位符解析和可监听的类型化配置值。
package config

import "context"

// KeyValue 是配置源中的一条数据；空 Format 表示点分路径下的文本值。
// 非空 Format 的数据必须解码为对象，Key 仅用于标识来源。
type KeyValue struct {
	Key    string
	Value  []byte
	Format string
}

// Source 提供初始配置和增量监听。后添加的来源在首次加载时优先。
// Watch 只负责建立监听；返回的监听器由 Config 负责停止。
// 实现必须遵守 ctx 的取消，并允许监听器的 Stop 与 Next 并发执行。
// 返回的 KeyValue 及其字节切片交由调用方持有，实现不得继续修改或复用。
type Source interface {
	Load(ctx context.Context) ([]*KeyValue, error)
	Watch(ctx context.Context) (Watcher, error)
}

// Watcher 逐批返回配置增量，省略的键保留原值，null 覆盖原值。
// Next 必须阻塞直到有更新、发生错误或 ctx 被取消，不得持续返回空批次。
// Stop 必须幂等、释放资源，并解除进行中的 Next 阻塞。
// 同一 Watcher 的 Next 由 Config 串行调用。
// 返回的数据所有权约定与 Source 相同。
type Watcher interface {
	Next(ctx context.Context) ([]*KeyValue, error)
	Stop() error
}

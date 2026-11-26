package env

import (
	"context"
	"errors"
	"sync"

	"github.com/zhuud/boot/config"
)

// Watcher 是静态配置监听器，Next 等待取消或 Stop；必须由 NewWatcher 构造。
// Stop 可与 Next 并发执行，多次调用安全。
type Watcher struct {
	done chan struct{}
	once sync.Once
}

// NewWatcher 创建不会主动产生更新的环境变量监听器。
func NewWatcher() *Watcher {
	return &Watcher{done: make(chan struct{})}
}

// Next 阻塞直到 ctx 被取消或监听器被停止。
func (w *Watcher) Next(ctx context.Context) ([]*config.KeyValue, error) {
	if w.done == nil {
		return nil, errors.New("config: uninitialized env watcher")
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-w.done:
		return nil, context.Canceled
	}
}

// Stop 停止监听器并解除 Next 阻塞，多次调用安全。
func (w *Watcher) Stop() error {
	w.once.Do(func() {
		if w.done != nil {
			close(w.done)
		}
	})
	return nil
}

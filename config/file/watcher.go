package file

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/zhuud/boot/config"
)

type watcher struct {
	source    *Source
	watcher   *fsnotify.Watcher
	directory bool

	done     chan struct{}
	once     sync.Once
	closeErr error
}

func newWatcher(ctx context.Context, source *Source) (*watcher, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Stat(source.path)
	if err != nil {
		return nil, fmt.Errorf("stat config path: %w", err)
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("config: %q is not a regular file", source.path)
	}
	fsWatcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	path := source.path
	if !info.IsDir() {
		path = filepath.Dir(path)
	}
	if err := fsWatcher.Add(path); err != nil {
		return nil, errors.Join(err, fsWatcher.Close())
	}
	if info.IsDir() && filepath.Dir(path) != path {
		// 父目录的创建事件使整个配置目录替换后仍能重新建立监听。
		if err := fsWatcher.Add(filepath.Dir(path)); err != nil {
			return nil, errors.Join(err, fsWatcher.Close())
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, fsWatcher.Close())
	}
	return &watcher{
		source: source, watcher: fsWatcher, directory: info.IsDir(), done: make(chan struct{}),
	}, nil
}

func (w *watcher) Next(ctx context.Context) ([]*config.KeyValue, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-w.done:
			return nil, context.Canceled
		case err, ok := <-w.watcher.Errors:
			if !ok {
				return nil, context.Canceled
			}
			return nil, err
		case event, ok := <-w.watcher.Events:
			if !ok {
				return nil, context.Canceled
			}
			if event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename|fsnotify.Remove) == 0 {
				continue
			}
			if w.directory && event.Name == w.source.path {
				if err := w.settle(ctx); err != nil {
					return nil, err
				}
				if err := w.watcher.Add(w.source.path); err != nil {
					return nil, fmt.Errorf("restore config directory watch: %w", err)
				}
				return w.source.Load(ctx)
			}
			if !w.relevant(event.Name) {
				continue
			}
			// 留出短暂写入窗口，避免常见 truncate/write 保存读到半份数据。
			if err := w.settle(ctx); err != nil {
				return nil, err
			}
			info, err := os.Stat(event.Name)
			if w.directory && (os.IsNotExist(err) || err == nil && info.IsDir()) {
				// 目录增量不把删除解释为清空；与对象合并的省略语义一致。
				continue
			}
			value, err := loadFile(ctx, event.Name)
			if err != nil {
				return nil, err
			}
			return []*config.KeyValue{value}, nil
		}
	}
}

func (w *watcher) Stop() error {
	w.once.Do(func() {
		close(w.done)
		w.closeErr = w.watcher.Close()
	})
	return w.closeErr
}

func (w *watcher) relevant(path string) bool {
	if !w.directory {
		return path == w.source.path
	}
	return filepath.Dir(path) == w.source.path && !strings.HasPrefix(filepath.Base(path), ".")
}

func (w *watcher) settle(ctx context.Context) error {
	timer := time.NewTimer(10 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-w.done:
		return context.Canceled
	case <-timer.C:
		return nil
	}
}

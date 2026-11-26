package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"sync"
	"time"
)

// ErrNotFound 表示请求的配置键不存在。
var ErrNotFound = errors.New("config: key not found")

// ErrClosed 表示配置实例已经关闭。
var ErrClosed = errors.New("config: closed")

// Observer 同步接收变更键及该次更新的独立快照。
// 回调按批次串行执行，可调用 Value、Scan 和 Watch，不得调用 Load 或 Close。
// 慢回调会阻塞后续更新，Close 会等待回调返回。
type Observer func(key string, value *Value)

// Config 管理配置源、已发布的配置树和监听生命周期，不得复制。
// 读取、Watch、Load 和 Close 可并发调用；Value 句柄随成功的更新自动刷新。
// Load 只成功执行一次，失败可重试；Close 幂等并等待全部后台工作退出。
// 零值等价于不含配置源的实例；Close 后仍可读取最后一次成功发布的配置。
type Config struct {
	options configOptions

	lifecycleMu sync.Mutex
	loaded      bool
	cancel      context.CancelFunc
	workers     sync.WaitGroup
	watchers    []Watcher
	closeErr    error

	stateMu   sync.RWMutex
	closed    bool
	data      map[string]any
	values    map[string]*Value
	observers map[string]Observer
}

type update struct {
	values []*KeyValue
	err    error
}

type notification struct {
	key      string
	value    *Value
	observer Observer
}

// New 创建可读取的空配置实例；Load 成功后开始监听，Close 释放监听资源。
func New(options ...Option) *Config {
	var settings configOptions
	for _, option := range options {
		if option != nil {
			option(&settings)
		}
	}
	return &Config{options: settings}
}

// Load 按来源顺序加载配置，整批解码、合并和解析成功后一次发布。
// ctx 只控制本次加载；后台监听独立运行直到 Close。
// 失败会关闭本次创建的全部监听器并保留原有配置，重复成功调用不重复监听。
func (c *Config) Load(ctx context.Context) error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c.stateMu.RLock()
	closed := c.closed
	c.stateMu.RUnlock()
	if closed {
		return ErrClosed
	}
	if c.loaded {
		return nil
	}
	options := c.options
	if options.decoder == nil {
		options.decoder = defaultDecoder
	}
	if options.resolver == nil {
		options.resolver = defaultResolver
	}
	if options.merge == nil {
		options.merge = defaultMerge
	}

	var watchers []Watcher
	var keyValues []*KeyValue
	for i, source := range options.sources {
		// 先建立监听，再读取初值，覆盖读取期间发生的文件变化。
		watcher, err := source.Watch(ctx)
		if err != nil {
			return errors.Join(fmt.Errorf("watch source %d: %w", i, err), stopWatchers(watchers))
		}
		if isNil(watcher) {
			return errors.Join(fmt.Errorf("watch source %d: nil watcher", i), stopWatchers(watchers))
		}
		watchers = append(watchers, watcher)
		values, err := source.Load(ctx)
		if err != nil {
			return errors.Join(fmt.Errorf("load source %d: %w", i, err), stopWatchers(watchers))
		}
		keyValues = append(keyValues, values...)
	}
	reader := &reader{options: options}
	values, err := reader.apply(keyValues)
	if err != nil {
		return errors.Join(err, stopWatchers(watchers))
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, stopWatchers(watchers))
	}
	c.publish(values)
	c.loaded = true
	c.watchers = watchers
	if len(watchers) == 0 {
		return nil
	}
	watchContext, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	updates := make(chan update)
	c.workers.Add(len(watchers) + 1)
	for _, watcher := range watchers {
		go c.watch(watchContext, watcher, updates)
	}
	go c.run(watchContext, reader, updates)
	return nil
}

// Scan 将当前整棵配置树扫描到 JSON 或 Protobuf 目标。
func (c *Config) Scan(target any) error {
	c.stateMu.RLock()
	values := c.data
	c.stateMu.RUnlock()
	if values == nil {
		values = map[string]any{}
	}
	data, err := json.Marshal(values)
	if err != nil {
		return err
	}
	return unmarshalJSON(data, target)
}

// Value 返回点分路径的可并发读取句柄；缺失键的转换方法返回 ErrNotFound。
// 已存在键的句柄会跟随成功更新，包括类型变化和 null。
func (c *Config) Value(key string) *Value {
	c.stateMu.RLock()
	value := c.values[key]
	c.stateMu.RUnlock()
	if value != nil {
		return value
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if value := c.values[key]; value != nil {
		return value
	}
	data, ok := lookup(c.data, key)
	if !ok {
		return newValue(nil, ErrNotFound)
	}
	value = newValue(data, nil)
	if c.values == nil {
		c.values = make(map[string]*Value)
	}
	c.values[key] = value
	return value
}

// Watch 注册已有键的观察者，同一键最后一次注册生效；nil 取消注册。
// 初始注册不触发回调；后续值变化或被覆盖为缺失时触发。
func (c *Config) Watch(key string, observer Observer) error {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.closed {
		return ErrClosed
	}
	if observer == nil {
		delete(c.observers, key)
		return nil
	}
	if _, ok := lookup(c.data, key); !ok {
		return fmt.Errorf("watch %q: %w", key, ErrNotFound)
	}
	if c.observers == nil {
		c.observers = make(map[string]Observer)
	}
	c.observers[key] = observer
	return nil
}

// Close 停止全部监听并等待回调退出，合并返回所有关闭错误。
// 不得在 Observer 或 ErrorFunc 中同步调用。
func (c *Config) Close() error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	c.stateMu.Lock()
	if c.closed {
		c.stateMu.Unlock()
		return c.closeErr
	}
	c.closed = true
	c.stateMu.Unlock()
	if c.cancel != nil {
		c.cancel()
	}
	c.closeErr = stopWatchers(c.watchers)
	c.workers.Wait()
	return c.closeErr
}

func (c *Config) watch(ctx context.Context, watcher Watcher, updates chan<- update) {
	defer c.workers.Done()
	for ctx.Err() == nil {
		values, err := watcher.Next(ctx)
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
			return
		}
		if len(values) > 0 || err != nil {
			select {
			case <-ctx.Done():
				return
			case updates <- update{values: values, err: err}:
			}
		}
		// 临时错误和错误实现返回的空批次均退避，避免忙循环。
		if err != nil || len(values) == 0 {
			timer := time.NewTimer(time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (c *Config) run(ctx context.Context, reader *reader, updates <-chan update) {
	defer c.workers.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case next := <-updates:
			if ctx.Err() != nil {
				return
			}
			if next.err != nil {
				c.report(ctx, next.err)
				continue
			}
			values, err := reader.apply(next.values)
			if err != nil {
				c.report(ctx, err)
				continue
			}
			for _, notice := range c.publish(values) {
				notice.observer(notice.key, notice.value)
			}
		}
	}
}

func (c *Config) publish(values map[string]any) []notification {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	var notifications []notification
	for key, observer := range c.observers {
		old, hadValue := lookup(c.data, key)
		next, hasValue := lookup(values, key)
		if hadValue != hasValue || !reflect.DeepEqual(old, next) {
			var err error
			if !hasValue {
				err = ErrNotFound
			}
			notifications = append(notifications, notification{key: key, value: newValue(next, err), observer: observer})
		}
	}
	for key, value := range c.values {
		next, ok := lookup(values, key)
		var err error
		if !ok {
			err = ErrNotFound
		}
		value.state.Store(&valueState{data: next, err: err})
	}
	c.data = values
	return notifications
}

func (c *Config) report(ctx context.Context, err error) {
	if c.options.errorFunc != nil {
		c.options.errorFunc(err)
		return
	}
	slog.ErrorContext(ctx, "Config update failed", "error", err)
}

func stopWatchers(watchers []Watcher) error {
	var result error
	for _, watcher := range watchers {
		result = errors.Join(result, watcher.Stop())
	}
	return result
}

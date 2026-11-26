// Package env 提供按前缀筛选的环境变量配置源。
package env

import (
	"context"
	"os"
	"strings"

	"github.com/zhuud/boot/config"
)

// Source 读取环境变量；构造后可并发使用，零值读取全部变量。
// 原样保留键的大小写；前缀匹配后去掉前缀及紧随其后的一个下划线。
type Source struct {
	prefixes []string
}

// NewSource 创建环境变量源，多个前缀按声明顺序匹配。
func NewSource(prefixes ...string) *Source {
	return &Source{prefixes: append([]string(nil), prefixes...)}
}

// Load 读取进程环境快照；变量内容始终作为文本，值内的等号会保留。
func (s *Source) Load(ctx context.Context) ([]*config.KeyValue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.load(os.Environ()), nil
}

// Watch 返回静态监听器，环境变量不会自动刷新。
func (s *Source) Watch(ctx context.Context) (config.Watcher, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return NewWatcher(), nil
}

func (s *Source) load(environ []string) []*config.KeyValue {
	var values []*config.KeyValue
	for _, entry := range environ {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			continue
		}
		if len(s.prefixes) > 0 {
			prefix, ok := matchPrefix(s.prefixes, key)
			if !ok {
				continue
			}
			key = strings.TrimPrefix(key, prefix)
			key = strings.TrimPrefix(key, "_")
		}
		if key != "" {
			values = append(values, &config.KeyValue{Key: key, Value: []byte(value)})
		}
	}
	return values
}

func matchPrefix(prefixes []string, key string) (string, bool) {
	for _, prefix := range prefixes {
		if strings.HasPrefix(key, prefix) {
			return prefix, true
		}
	}
	return "", false
}

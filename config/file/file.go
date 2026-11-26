// Package file 提供文件或目录配置源及文件变更监听。
package file

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/zhuud/boot/config"
)

// Source 读取一个文件或目录中的直接子文件，可并发使用。
// 路径由 NewSource 校验；零值的 Load、Watch 返回错误。
type Source struct {
	path string
}

// NewSource 创建文件源并固定绝对路径；不要求文件此时已经存在。
// 目录内按文件名字典序合并，跳过隐藏文件和子目录，不递归读取。
func NewSource(path string) (*Source, error) {
	if path == "" {
		return nil, errors.New("config: empty file path")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve config path: %w", err)
	}
	return &Source{path: absolute}, nil
}

// Load 读取文件或整个目录，ctx 取消时在文件操作边界退出。
func (s *Source) Load(ctx context.Context) ([]*config.KeyValue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Stat(s.path)
	if err != nil {
		return nil, fmt.Errorf("stat config path: %w", err)
	}
	if !info.IsDir() {
		value, err := loadFile(ctx, s.path)
		if err != nil {
			return nil, err
		}
		return []*config.KeyValue{value}, nil
	}
	entries, err := os.ReadDir(s.path)
	if err != nil {
		return nil, fmt.Errorf("read config directory: %w", err)
	}
	var values []*config.KeyValue
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		value, err := loadFile(ctx, filepath.Join(s.path, entry.Name()))
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, nil
}

// Watch 建立监听；单文件监听父目录，以支持编辑器的原子替换保存。
// 返回的监听器由调用方 Stop，或交给 Config.Close 管理。
func (s *Source) Watch(ctx context.Context) (config.Watcher, error) {
	return newWatcher(ctx, s)
}

func loadFile(ctx context.Context, path string) (*config.KeyValue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat config file %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("config: %q is not a regular file", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open config file %q: %w", path, err)
	}
	data, readErr := io.ReadAll(file)
	closeErr := file.Close()
	if err := errors.Join(readErr, closeErr, ctx.Err()); err != nil {
		return nil, fmt.Errorf("read config file %q: %w", path, err)
	}
	return &config.KeyValue{Key: filepath.Base(path), Format: format(path), Value: data}, nil
}

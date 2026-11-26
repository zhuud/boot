// Package file 为 log 提供按大小轮转的文件 writer。
package file

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"gopkg.in/natefinch/lumberjack.v2"
)

const defaultMaxSize = 100

var _ io.WriteCloser = (*lumberjack.Logger)(nil)

// Option 配置 [NewWriter]。
type Option func(*lumberjack.Logger)

// WithMaxSize 设置轮转前的最大大小，单位兆字节。默认为 100。最后一次生效。
func WithMaxSize(megabytes int) Option {
	return func(writer *lumberjack.Logger) { writer.MaxSize = megabytes }
}

// WithMaxBackups 设置保留的旧文件最大个数。默认为 0，表示不按数量删除。最后一次生效。
func WithMaxBackups(count int) Option {
	return func(writer *lumberjack.Logger) { writer.MaxBackups = count }
}

// WithMaxAge 设置旧文件保留的最大天数。默认为 0，表示不按天数删除。最后一次生效。
func WithMaxAge(days int) Option {
	return func(writer *lumberjack.Logger) { writer.MaxAge = days }
}

// WithCompress 打开或关闭轮转文件的 gzip 压缩。最后一次生效；默认关闭。
func WithCompress(enabled bool) Option {
	return func(writer *lumberjack.Logger) { writer.Compress = enabled }
}

// WithLocalTime 用本地时间而不是 UTC 生成备份文件名。默认为 true。最后一次生效。
func WithLocalTime(enabled bool) Option {
	return func(writer *lumberjack.Logger) { writer.LocalTime = enabled }
}

// NewWriter 校验后返回原始 [*lumberjack.Logger]，使用调用方传入的文件路径。
// 构造时创建目录并试打开文件；目录或权限错误在此时返回。
// 同一进程内写同一路径的调用方应共享一个 Writer，避免多个实例独立轮转同一文件。
func NewWriter(filename string, options ...Option) (*lumberjack.Logger, error) {
	writer := &lumberjack.Logger{
		Filename:  filename,
		MaxSize:   defaultMaxSize,
		LocalTime: true,
	}
	for _, option := range options {
		if option != nil {
			option(writer)
		}
	}
	if err := validate(writer); err != nil {
		return nil, err
	}
	return writer, nil
}

func validate(writer *lumberjack.Logger) error {
	if writer.Filename == "" {
		return fmt.Errorf("filename must not be empty")
	}
	if writer.MaxSize <= 0 {
		return fmt.Errorf("maxSize must be > 0")
	}
	if writer.MaxBackups < 0 {
		return fmt.Errorf("maxBackups must be >= 0")
	}
	if writer.MaxAge < 0 {
		return fmt.Errorf("maxAge must be >= 0")
	}
	dir := filepath.Dir(writer.Filename)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	file, err := os.OpenFile(writer.Filename, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open %s: %w", writer.Filename, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close %s: %w", writer.Filename, err)
	}
	return nil
}

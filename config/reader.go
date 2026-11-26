package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"gopkg.in/yaml.v3"
)

// reader 只由首次加载或唯一更新协程持有，发布的配置树不再修改。
// raw 保留占位符，避免下一次增量到达时丢失依赖关系。
type reader struct {
	options configOptions
	raw     map[string]any
}

func (r *reader) apply(keyValues []*KeyValue) (map[string]any, error) {
	merged := cloneMap(r.raw)
	for _, keyValue := range keyValues {
		if keyValue == nil {
			return nil, errors.New("config: nil key-value")
		}
		decoded := make(map[string]any)
		if err := r.options.decoder(keyValue, decoded); err != nil {
			return nil, fmt.Errorf("decode config %q: %w", keyValue.Key, err)
		}
		if err := r.options.merge(&merged, convertMap(decoded)); err != nil {
			return nil, fmt.Errorf("merge config %q: %w", keyValue.Key, err)
		}
	}
	resolved := cloneMap(merged)
	if err := r.options.resolver(resolved); err != nil {
		return nil, fmt.Errorf("resolve config: %w", err)
	}
	// 自定义扩展可能保留参数引用，边界处复制后再发布。
	r.raw = cloneMap(merged)
	return cloneMap(resolved), nil
}

func defaultDecoder(source *KeyValue, target map[string]any) error {
	if source.Format == "" {
		if source.Key == "" {
			return errors.New("config: empty key")
		}
		assignPath(target, source.Key, string(source.Value))
		return nil
	}
	var decoded map[string]any
	switch strings.ToLower(source.Format) {
	case "json":
		if len(source.Value) == 0 {
			return nil
		}
		if err := json.Unmarshal(source.Value, &decoded); err != nil {
			return err
		}
	case "yaml", "yml":
		if err := yaml.Unmarshal(source.Value, &decoded); err != nil {
			return err
		}
	default:
		return fmt.Errorf("config: unsupported format %q", source.Format)
	}
	mergeMap(target, convertMap(decoded).(map[string]any))
	return nil
}

func assignPath(target map[string]any, path string, value any) {
	keys := strings.Split(path, ".")
	for _, key := range keys[:len(keys)-1] {
		child, ok := target[key].(map[string]any)
		if !ok {
			child = make(map[string]any)
			target[key] = child
		}
		target = child
	}
	target[keys[len(keys)-1]] = value
}

func lookup(values map[string]any, path string) (any, bool) {
	for {
		key, rest, nested := strings.Cut(path, ".")
		value, ok := values[key]
		if !ok || !nested {
			return value, ok
		}
		values, ok = value.(map[string]any)
		if !ok {
			return nil, false
		}
		path = rest
	}
}

func unmarshalJSON(data []byte, target any) error {
	if isNil(target) {
		return errors.New("config: nil scan target")
	}
	if message, ok := target.(proto.Message); ok {
		return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(data, message)
	}
	return json.Unmarshal(data, target)
}

package config

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"sync/atomic"
	"time"
)

// Value 是可并发读取和替换的配置值，不得复制。
// 零值表示 null；不存在的键通过 ErrNotFound 区分。
// Load、Map、Slice 返回独立数据，调用方修改不会污染配置。
type Value struct {
	state atomic.Pointer[valueState]
}

type valueState struct {
	data any
	err  error
}

func newValue(data any, err error) *Value {
	value := &Value{}
	value.state.Store(&valueState{data: data, err: err})
	return value
}

// Bool 将布尔值、0/1 和 strconv.ParseBool 接受的字符串转换为 bool。
func (v *Value) Bool() (bool, error) {
	data, err := v.current()
	if err != nil {
		return false, err
	}
	text, err := scalarString(data)
	if err != nil {
		return false, err
	}
	return strconv.ParseBool(text)
}

// Int 将数值或十进制整数字符串转换为 int64，小数截断，越界返回错误。
func (v *Value) Int() (int64, error) {
	data, err := v.current()
	if err != nil {
		return 0, err
	}
	value := reflect.ValueOf(data)
	switch value.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return value.Int(), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		number := value.Uint()
		if number <= math.MaxInt64 {
			return int64(number), nil
		}
	case reflect.Float32, reflect.Float64:
		number := value.Float()
		if !math.IsNaN(number) && number >= -0x1p63 && number < 0x1p63 {
			return int64(number), nil
		}
	case reflect.String:
		return strconv.ParseInt(value.String(), 10, 64)
	default:
		return 0, fmt.Errorf("config: cannot convert %T to int64", data)
	}
	return 0, fmt.Errorf("config: %T overflows int64", data)
}

// Float 将数值或浮点字符串转换为 float64。
func (v *Value) Float() (float64, error) {
	data, err := v.current()
	if err != nil {
		return 0, err
	}
	value := reflect.ValueOf(data)
	switch value.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(value.Int()), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(value.Uint()), nil
	case reflect.Float32, reflect.Float64:
		return value.Float(), nil
	case reflect.String:
		return strconv.ParseFloat(value.String(), 64)
	default:
		return 0, fmt.Errorf("config: cannot convert %T to float64", data)
	}
}

// String 将标量、字节串或 fmt.Stringer 转换为字符串。
func (v *Value) String() (string, error) {
	data, err := v.current()
	if err != nil {
		return "", err
	}
	return scalarString(data)
}

// Duration 按纳秒读取整数，或解析带单位的字符串，例如 "500ms"。
func (v *Value) Duration() (time.Duration, error) {
	data, err := v.current()
	if err != nil {
		return 0, err
	}
	if text, ok := data.(string); ok {
		if duration, err := time.ParseDuration(text); err == nil {
			return duration, nil
		}
	}
	// 使用同一份快照，避免并发更新改变本次转换所读取的值。
	integer, err := newValue(data, nil).Int()
	return time.Duration(integer), err
}

// Slice 返回数组元素的独立句柄，不跟随后续更新。
func (v *Value) Slice() ([]*Value, error) {
	data, err := v.current()
	if err != nil {
		return nil, err
	}
	values, ok := data.([]any)
	if !ok {
		return nil, fmt.Errorf("config: cannot convert %T to slice", data)
	}
	result := make([]*Value, len(values))
	for i, value := range values {
		result[i] = newValue(value, nil)
	}
	return result, nil
}

// Map 返回对象成员的独立句柄，不跟随后续更新。
func (v *Value) Map() (map[string]*Value, error) {
	data, err := v.current()
	if err != nil {
		return nil, err
	}
	values, ok := data.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("config: cannot convert %T to map", data)
	}
	result := make(map[string]*Value, len(values))
	for key, value := range values {
		result[key] = newValue(value, nil)
	}
	return result, nil
}

// Scan 使用 JSON 字段规则解码当前快照，也支持 Protobuf，忽略其未知字段。
func (v *Value) Scan(target any) error {
	data, err := v.current()
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return unmarshalJSON(encoded, target)
}

// Load 返回当前值的副本；不存在的键和 null 均返回 nil，需区分时使用 Scan。
func (v *Value) Load() any {
	state := v.state.Load()
	if state == nil {
		return nil
	}
	return cloneValue(state.data)
}

// Store 用一份配置树副本替换此句柄，可存入 null 或不同类型。
// 只修改当前句柄，不写回配置源、不触发观察者；后续配置更新可再次覆盖它。
// 数据类型和无环约束与 Decoder 相同，其他自定义对象须保持不可变。
func (v *Value) Store(data any) {
	v.state.Store(&valueState{data: cloneValue(data)})
}

func (v *Value) current() (any, error) {
	state := v.state.Load()
	if state == nil {
		return nil, nil
	}
	return state.data, state.err
}

// Read 读取配置并转换为 T，支持布尔、有符号整数、浮点数、字符串及其具名类型。
// time.Duration 按 Duration 规则读取，其余类型使用 Scan。
// 数字缩窄时检查溢出；缺失键返回可由 errors.Is 匹配的 ErrNotFound。
func Read[T any](config *Config, key string) (T, error) {
	var result T
	value := config.Value(key)
	target := reflect.ValueOf(&result).Elem()
	var err error
	if target.Type() == reflect.TypeFor[time.Duration]() {
		var duration time.Duration
		duration, err = value.Duration()
		target.SetInt(int64(duration))
	} else {
		switch target.Kind() {
		case reflect.Bool:
			var parsed bool
			parsed, err = value.Bool()
			target.SetBool(parsed)
		case reflect.String:
			var parsed string
			parsed, err = value.String()
			target.SetString(parsed)
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			var parsed int64
			parsed, err = value.Int()
			if err == nil && target.OverflowInt(parsed) {
				err = fmt.Errorf("config: value overflows %s", target.Type())
			}
			target.SetInt(parsed)
		case reflect.Float32, reflect.Float64:
			var parsed float64
			parsed, err = value.Float()
			if err == nil && target.OverflowFloat(parsed) {
				err = fmt.Errorf("config: value overflows %s", target.Type())
			}
			target.SetFloat(parsed)
		default:
			err = value.Scan(&result)
		}
	}
	if err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}

func scalarString(data any) (string, error) {
	if value, ok := data.([]byte); ok {
		return string(value), nil
	}
	if value, ok := data.(fmt.Stringer); ok && !isNil(value) {
		return value.String(), nil
	}
	value := reflect.ValueOf(data)
	switch value.Kind() {
	case reflect.String:
		return value.String(), nil
	case reflect.Bool:
		return strconv.FormatBool(value.Bool()), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(value.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(value.Uint(), 10), nil
	case reflect.Float32, reflect.Float64:
		return strconv.FormatFloat(value.Float(), 'f', -1, value.Type().Bits()), nil
	default:
		return "", fmt.Errorf("config: cannot convert %T to string", data)
	}
}

package config

import (
	"errors"
	"reflect"
	"testing"
)

func TestDecodeFormats(t *testing.T) {
	tests := []struct {
		name     string
		keyValue *KeyValue
		want     map[string]any
		wantErr  bool
	}{
		{name: "json", keyValue: &KeyValue{Format: "json", Value: []byte(`{"a":{"b":1},"nil":null}`)}, want: map[string]any{"a": map[string]any{"b": float64(1)}, "nil": nil}},
		{name: "yaml", keyValue: &KeyValue{Format: "yaml", Value: []byte("a:\n  b: true\n  list:\n    - 1\n    - two\n")}, want: map[string]any{"a": map[string]any{"b": true, "list": []any{1, "two"}}}},
		{name: "yml", keyValue: &KeyValue{Format: "yml", Value: []byte("name: boot")}, want: map[string]any{"name": "boot"}},
		{name: "path", keyValue: &KeyValue{Key: "server.port", Value: []byte("8080")}, want: map[string]any{"server": map[string]any{"port": "8080"}}},
		{name: "empty", keyValue: &KeyValue{Format: "json"}, want: map[string]any{}},
		{name: "bad format", keyValue: &KeyValue{Format: "unknown", Value: []byte("bad")}, wantErr: true},
		{name: "empty unknown format", keyValue: &KeyValue{Format: "unknown"}, wantErr: true},
		{name: "bad json", keyValue: &KeyValue{Format: "json", Value: []byte("{")}, wantErr: true},
		{name: "array root", keyValue: &KeyValue{Format: "json", Value: []byte("[]")}, wantErr: true},
		{name: "empty key", keyValue: &KeyValue{}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := make(map[string]any)
			err := defaultDecoder(tt.keyValue, got)
			if (err != nil) != tt.wantErr {
				t.Fatalf("decode(%s) got %v; wantErr %v", tt.name, err, tt.wantErr)
			}
			if err == nil && !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("decode(%s) got %#v; want %#v", tt.name, got, tt.want)
			}
		})
	}
}

func TestMergeNormalizationAndOwnership(t *testing.T) {
	original := map[any]any{"server": map[any]any{"name": []byte("boot")}, "array": []any{map[any]any{1: "one"}}}
	values := map[string]any{"server": map[string]any{"port": 8000}, "array": []any{"old"}}
	if err := defaultMerge(&values, original); err != nil {
		t.Fatal(err)
	}
	original["server"].(map[any]any)["name"] = []byte("changed")
	want := map[string]any{"server": map[string]any{"port": 8000, "name": "boot"}, "array": []any{map[string]any{"1": "one"}}}
	if !reflect.DeepEqual(values, want) {
		t.Fatalf("merge got %#v; want %#v", values, want)
	}
	if err := defaultMerge(&values, map[string]any{"server": nil}); err != nil {
		t.Fatal(err)
	}
	if values["server"] != nil {
		t.Fatalf("null merge got %v; want nil", values["server"])
	}
	if err := defaultMerge(values, map[string]any{}); err == nil {
		t.Fatal("non-pointer destination got nil; want error")
	}
	if err := defaultMerge(&values, []any{}); err == nil {
		t.Fatal("array source got nil; want error")
	}
	var destination *map[string]any
	if err := defaultMerge(destination, map[string]any{}); err == nil {
		t.Fatal("nil destination got nil; want error")
	}
}

func TestCustomOptionsAndRollback(t *testing.T) {
	failure := errors.New("invalid merge")
	fail := false
	resolverCalls := 0
	var settings configOptions
	WithDecoder(func(source *KeyValue, target map[string]any) error {
		target[source.Key] = string(source.Value)
		return nil
	})(&settings)
	WithResolver(func(values map[string]any) error { resolverCalls++; values["resolved"] = true; return nil })(&settings)
	WithMergeFunc(func(destination, source any) error {
		if fail {
			return failure
		}
		return defaultMerge(destination, source)
	})(&settings)
	reader := &reader{options: settings}
	got, err := reader.apply([]*KeyValue{{Key: "key", Value: []byte("first")}})
	if err != nil || got["key"] != "first" || got["resolved"] != true {
		t.Fatalf("custom pipeline got %#v, %v; want decoded and resolved", got, err)
	}
	fail = true
	if _, err := reader.apply([]*KeyValue{{Key: "key", Value: []byte("second")}}); !errors.Is(err, failure) {
		t.Fatalf("failed merge got %v; want sentinel", err)
	}
	if reader.raw["key"] != "first" || resolverCalls != 1 {
		t.Fatalf("rollback got raw=%v, resolver calls=%d; want first, 1", reader.raw, resolverCalls)
	}
	if _, err := reader.apply([]*KeyValue{nil}); err == nil {
		t.Fatal("nil key-value got nil; want error")
	}
}

func TestOptionOwnershipAndNilDefaults(t *testing.T) {
	first := newMemorySource(`{"value":1}`)
	second := newMemorySource(`{"value":2}`)
	sources := []Source{first}
	option := WithSource(sources...)
	sources[0] = second
	config := loadForTest(t, option, WithDecoder(nil), WithResolver(nil), WithMergeFunc(nil))
	got, err := Read[int](config, "value")
	if err != nil || got != 1 {
		t.Fatalf("captured source got %d, %v; want 1", got, err)
	}
}

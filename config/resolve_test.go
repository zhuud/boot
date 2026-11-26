package config

import (
	"reflect"
	"testing"
)

func TestResolve(t *testing.T) {
	tests := []struct {
		name  string
		input string
		typed bool
		want  any
	}{
		{name: "missing", input: "${missing}", want: ""},
		{name: "default", input: "${missing:8080}", want: "8080"},
		{name: "colon in default", input: "${missing:http://localhost:80}", want: "http://localhost:80"},
		{name: "empty", input: "${empty:fallback}", want: ""},
		{name: "path", input: "${server.port}", want: "8080"},
		{name: "multiple", input: "host:${server.port}/${name}", want: "host:8080/boot"},
		{name: "no braces", input: "$name", want: "$name"},
		{name: "chain", input: "${alias}", want: "boot"},
		{name: "integer", input: "${server.port}", typed: true, want: int64(8080)},
		{name: "boolean", input: "${missing:true}", typed: true, want: true},
		{name: "false", input: "${missing:false}", typed: true, want: false},
		{name: "float", input: "${missing:1.25}", typed: true, want: 1.25},
		{name: "scientific", input: "${missing:1e3}", typed: true, want: float64(1000)},
		{name: "quoted", input: `${missing:"8080"}`, typed: true, want: "8080"},
		{name: "typed mixed", input: "host:${server.port}/${name}", typed: true, want: "host:8080/boot"},
		{name: "literal", input: "123", typed: true, want: "123"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := map[string]any{"server": map[string]any{"port": 8080}, "name": "boot", "alias": "${name}", "empty": "", "value": tt.input}
			if err := resolve(values, tt.typed); err != nil {
				t.Fatal(err)
			}
			if got := values["value"]; !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("resolve(%q) got %#v; want %#v", tt.input, got, tt.want)
			}
		})
	}
}

func TestResolveNestedArraysAndCycles(t *testing.T) {
	values := map[string]any{"port": "80", "array": []any{[]any{"${port}", map[string]any{"value": "${port}"}}}}
	if err := resolve(values, true); err != nil {
		t.Fatal(err)
	}
	want := []any{[]any{int64(80), map[string]any{"value": int64(80)}}}
	if !reflect.DeepEqual(values["array"], want) {
		t.Fatalf("nested arrays got %#v; want %#v", values["array"], want)
	}
	tests := []map[string]any{{"a": "${a}"}, {"a": "${b}", "b": "${a}"}, {"a": "${b}", "b": map[string]any{"value": 1}}}
	for _, values := range tests {
		if err := resolve(values, false); err == nil {
			t.Fatalf("resolve(%v) got nil; want cycle/type error", values)
		}
	}
}

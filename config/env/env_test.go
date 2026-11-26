package env

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/zhuud/boot/config"
)

func TestPrefixesAndValues(t *testing.T) {
	tests := []struct {
		name     string
		prefixes []string
		want     map[string]string
	}{
		{name: "all", want: map[string]string{"APP_NAME": "boot", "APP_PORT": "80", "OTHER_VALUE": "a=b", "APP": "ignored", "APP_": "ignored", "_KEY": "x"}},
		{name: "prefix", prefixes: []string{"APP"}, want: map[string]string{"NAME": "boot", "PORT": "80"}},
		{name: "multiple", prefixes: []string{"APP_", "OTHER"}, want: map[string]string{"NAME": "boot", "PORT": "80", "VALUE": "a=b"}},
		{name: "empty prefix", prefixes: []string{""}, want: map[string]string{"APP_NAME": "boot", "APP_PORT": "80", "OTHER_VALUE": "a=b", "APP": "ignored", "APP_": "ignored", "KEY": "x"}},
	}
	environ := []string{"APP_NAME=boot", "APP_PORT=80", "OTHER_VALUE=a=b", "APP=ignored", "APP_=ignored", "_KEY=x", "=empty", "malformed"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := NewSource(tt.prefixes...)
			values := source.load(environ)
			got := make(map[string]string)
			for _, value := range values {
				got[value.Key] = string(value.Value)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("prefixes %v got %v; want %v", tt.prefixes, got, tt.want)
			}
		})
	}
}

func TestLoadAndCancellation(t *testing.T) {
	t.Setenv("BOOT_CONFIG_TEST_NAME", "boot")
	prefixes := []string{"BOOT_CONFIG_TEST_"}
	source := NewSource(prefixes...)
	prefixes[0] = "MUTATED_"
	loaded := config.New(config.WithSource(source))
	defer func() {
		if err := loaded.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := loaded.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := config.Read[string](loaded, "NAME"); err != nil || got != "boot" {
		t.Fatalf("env value got %q, %v; want boot", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := source.Load(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Load(canceled) got %v; want canceled", err)
	}
	if _, err := source.Watch(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Watch(canceled) got %v; want canceled", err)
	}
}

func TestWatcherStopUnblocksNext(t *testing.T) {
	watcher := NewWatcher()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := watcher.Next(ctx); result <- err }()
	if err := watcher.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("Next after Stop got %v; want canceled", err)
	}
	if err := watcher.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := watcher.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next stopped got %v; want canceled", err)
	}
}

func TestWatcherZeroValue(t *testing.T) {
	var watcher Watcher
	if _, err := watcher.Next(t.Context()); err == nil {
		t.Fatal("zero watcher got nil; want initialization error")
	}
	if err := watcher.Stop(); err != nil {
		t.Fatal(err)
	}
}

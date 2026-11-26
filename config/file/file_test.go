package file

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/zhuud/boot/config"
)

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}
func sourceForTest(t *testing.T, path string) *Source {
	t.Helper()
	source, err := NewSource(path)
	if err != nil {
		t.Fatal(err)
	}
	return source
}
func watchForTest(t *testing.T, source *Source) config.Watcher {
	t.Helper()
	watcher, err := source.Watch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := watcher.Stop(); err != nil {
			t.Error(err)
		}
	})
	return watcher
}
func nextForTest(t *testing.T, watcher config.Watcher) []*config.KeyValue {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	values, err := watcher.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return values
}

func TestLoadFileAndDirectory(t *testing.T) {
	directory := t.TempDir()
	writeFile(t, filepath.Join(directory, "b.json"), `{"port":9000}`)
	writeFile(t, filepath.Join(directory, "a.yaml"), "host: localhost\nport: 8000")
	writeFile(t, filepath.Join(directory, ".hidden.json"), `invalid`)
	if err := os.Mkdir(filepath.Join(directory, "subdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	source := sourceForTest(t, directory)
	values, err := source.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(values) != 2 || values[0].Key != "a.yaml" || values[1].Key != "b.json" {
		t.Fatalf("directory Load got %v; want a.yaml, b.json", values)
	}
	loaded := config.New(config.WithSource(source))
	defer func() {
		if err := loaded.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := loaded.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := config.Read[int](loaded, "port"); err != nil || got != 9000 {
		t.Fatalf("directory override got %d, %v; want 9000", got, err)
	}
	fileSource := sourceForTest(t, filepath.Join(directory, "b.json"))
	values, err = fileSource.Load(t.Context())
	if err != nil || len(values) != 1 || values[0].Format != "json" {
		t.Fatalf("file Load got %v, %v; want one json file", values, err)
	}
}

func TestWatchFileAtomicReplacement(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "config.json")
	writeFile(t, path, `{"port":1}`)
	watcher := watchForTest(t, sourceForTest(t, path))
	for _, data := range []string{`{"port":2}`, `{"port":3}`} {
		replacement := filepath.Join(directory, ".temporary")
		writeFile(t, replacement, data)
		if err := os.Rename(replacement, path); err != nil {
			t.Fatal(err)
		}
		values := nextForTest(t, watcher)
		if len(values) != 1 || string(values[0].Value) != data {
			t.Fatalf("atomic replacement got %v; want %s", values, data)
		}
	}
}

func TestWatchDirectoryFiltersHiddenAndSubdirectory(t *testing.T) {
	directory := t.TempDir()
	source := sourceForTest(t, directory)
	watcher := watchForTest(t, source)
	writeFile(t, filepath.Join(directory, ".hidden.json"), "ignored")
	if err := os.Mkdir(filepath.Join(directory, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(directory, "nested", "nested.json"), "ignored")
	writeFile(t, filepath.Join(directory, "visible.yaml"), "value: expected")
	values := nextForTest(t, watcher)
	if len(values) != 1 || values[0].Key != "visible.yaml" {
		t.Fatalf("directory event got %v; want visible.yaml", values)
	}
}

func TestWatchConfigIntegration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, path, "port: 80\naddress: localhost:${port}")
	loaded := config.New(config.WithSource(sourceForTest(t, path)))
	t.Cleanup(func() {
		if err := loaded.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := loaded.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	noticed := make(chan string, 1)
	if err := loaded.Watch("address", func(_ string, value *config.Value) {
		text, err := value.String()
		if err != nil {
			t.Error(err)
		}
		noticed <- text
	}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, "port: 90\naddress: localhost:${port}")
	select {
	case got := <-noticed:
		if got != "localhost:90" {
			t.Fatalf("file notice got %q; want localhost:90", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("file notice got timeout; want update")
	}
}

func TestInvalidPathCancellationAndStop(t *testing.T) {
	if _, err := NewSource(""); err == nil {
		t.Fatal("NewSource(empty) got nil; want error")
	}
	missing := sourceForTest(t, filepath.Join(t.TempDir(), "missing"))
	if _, err := missing.Load(t.Context()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load missing got %v; want not exist", err)
	}
	if _, err := missing.Watch(t.Context()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Watch missing got %v; want not exist", err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	writeFile(t, path, `{}`)
	source := sourceForTest(t, path)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := source.Load(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Load canceled got %v; want canceled", err)
	}
	if _, err := source.Watch(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Watch canceled got %v; want canceled", err)
	}
	watcher := watchForTest(t, source)
	waiting, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	result := make(chan error, 1)
	go func() { _, err := watcher.Next(waiting); result <- err }()
	if err := watcher.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("Next after Stop got %v; want canceled", err)
	}
	if err := watcher.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestFormat(t *testing.T) {
	tests := map[string]string{"": "", "a": "", "a.": "", "a.JSON": "json", "a.yaml": "yaml", "a.b.c": "c", "dir.with.dot/file": ""}
	for name, want := range tests {
		if got := format(name); !reflect.DeepEqual(got, want) {
			t.Errorf("format(%q) got %q; want %q", name, got, want)
		}
	}
}

func TestWatchDirectoryReplacement(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, "config")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(path, "settings.json"), `{"value":1}`)
	watcher := watchForTest(t, sourceForTest(t, path))
	if err := os.Rename(path, filepath.Join(parent, "old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(path, "settings.json"), `{"value":2}`)
	values := nextForTest(t, watcher)
	if len(values) != 1 || string(values[0].Value) != `{"value":2}` {
		t.Fatalf("directory replacement got %v; want updated settings", values)
	}
	writeFile(t, filepath.Join(path, "settings.json"), `{"value":3}`)
	values = nextForTest(t, watcher)
	if len(values) != 1 || string(values[0].Value) != `{"value":3}` {
		t.Fatalf("directory rewatch got %v; want updated settings", values)
	}
}

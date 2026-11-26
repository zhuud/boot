package config

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"
)

type memorySource struct {
	initial  []*KeyValue
	updates  chan update
	loadErr  error
	watchErr error
	stopErr  error
	loads    atomic.Int32
	stops    atomic.Int32
	stopped  chan struct{}
}

type memoryWatcher struct {
	source *memorySource
	done   chan struct{}
	once   sync.Once
}

func newMemorySource(data string) *memorySource {
	return &memorySource{initial: jsonValues(data), updates: make(chan update), stopped: make(chan struct{})}
}

func (s *memorySource) Load(ctx context.Context) ([]*KeyValue, error) {
	s.loads.Add(1)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.initial, s.loadErr
}

func (s *memorySource) Watch(ctx context.Context) (Watcher, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.watchErr != nil {
		return nil, s.watchErr
	}
	return &memoryWatcher{source: s, done: make(chan struct{})}, nil
}

func (w *memoryWatcher) Next(ctx context.Context) ([]*KeyValue, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-w.done:
		return nil, context.Canceled
	case next := <-w.source.updates:
		return next.values, next.err
	}
}

func (w *memoryWatcher) Stop() error {
	w.once.Do(func() {
		if w.source.stops.Add(1) == 1 {
			close(w.source.stopped)
		}
		close(w.done)
	})
	return w.source.stopErr
}

func jsonValues(data string) []*KeyValue {
	return []*KeyValue{{Key: "test.json", Format: "json", Value: []byte(data)}}
}

func loadForTest(t *testing.T, options ...Option) *Config {
	t.Helper()
	config := New(options...)
	t.Cleanup(func() {
		if err := config.Close(); err != nil {
			t.Errorf("Close() got %v; want nil", err)
		}
	})
	if err := config.Load(t.Context()); err != nil {
		t.Fatalf("Load() got %v; want nil", err)
	}
	return config
}

func receive[T any](t *testing.T, values <-chan T) T {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("receive got timeout; want event")
		var zero T
		return zero
	}
}

func sendUpdate(t *testing.T, source *memorySource, next update) {
	t.Helper()
	select {
	case source.updates <- next:
	case <-time.After(5 * time.Second):
		t.Fatal("send update got timeout; want accepted")
	}
}

func TestLoadMergeAndRead(t *testing.T) {
	first := newMemorySource(`{"server":{"host":"localhost","port":80},"url":"http://${server.host}:${PORT:8000}","list":[1,2]}`)
	second := newMemorySource(`{"server":{"port":8080},"PORT":"9000","list":[3],"null":null}`)
	config := loadForTest(t, nil, WithSource(first), WithSource(nil, second))
	want := map[string]any{"server": map[string]any{"host": "localhost", "port": float64(8080)}, "url": "http://localhost:9000", "PORT": "9000", "list": []any{float64(3)}, "null": nil}
	var got map[string]any
	if err := config.Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Scan() got %#v; want %#v", got, want)
	}
	type server struct {
		Host string
		Port int
	}
	parsed, err := Read[server](config, "server")
	if err != nil || parsed.Host != "localhost" || parsed.Port != 8080 {
		t.Fatalf("Read[server]() got %+v, %v; want localhost:8080", parsed, err)
	}
	if err := config.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if first.loads.Load() != 1 || second.loads.Load() != 1 {
		t.Fatal("repeated Load() got duplicate source reads; want one")
	}
	if _, err := Read[string](config, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Read(missing) got %v; want ErrNotFound", err)
	}
	if err := config.Value("null").Scan(&got); err != nil || got != nil {
		t.Fatalf("Scan(null) got %v, %v; want nil, nil", got, err)
	}
}

func TestLoadRollbackAndRetry(t *testing.T) {
	failure := errors.New("source unavailable")
	first := newMemorySource(`{"key":"first"}`)
	second := newMemorySource(`{"key":"second"}`)
	second.loadErr = failure
	config := New(WithSource(first, second))
	t.Cleanup(func() {
		if err := config.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := config.Load(t.Context()); !errors.Is(err, failure) {
		t.Fatalf("Load() got %v; want source error", err)
	}
	if first.stops.Load() != 1 || second.stops.Load() != 1 {
		t.Fatal("failed Load() did not stop every watcher")
	}
	if _, err := config.Value("key").String(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Value after failed Load got %v; want ErrNotFound", err)
	}
	second.loadErr = nil
	if err := config.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := Read[string](config, "key"); err != nil || got != "second" {
		t.Fatalf("Read after retry got %q, %v; want second", got, err)
	}
}

func TestLoadWatchFailureAndCloseErrors(t *testing.T) {
	failure := errors.New("watch failed")
	closeFailure := errors.New("close failed")
	first := newMemorySource(`{}`)
	first.stopErr = closeFailure
	second := newMemorySource(`{}`)
	second.watchErr = failure
	config := New(WithSource(first, second))
	err := config.Load(t.Context())
	if !errors.Is(err, failure) || !errors.Is(err, closeFailure) {
		t.Fatalf("Load() got %v; want both errors", err)
	}
	if first.stops.Load() != 1 {
		t.Fatal("failed watch did not release first watcher")
	}
	if err := config.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestUpdatesRollbackReferencesAndTypes(t *testing.T) {
	observed := make(chan *Value, 1)
	failures := make(chan error, 1)
	source := newMemorySource(`{"PORT":"8000","address":"localhost:${PORT}","value":"old"}`)
	config := loadForTest(t, WithSource(source), WithErrorFunc(func(err error) { failures <- err }))
	handle := config.Value("address")
	if err := config.Watch("address", func(_ string, value *Value) { observed <- value }); err != nil {
		t.Fatal(err)
	}
	sendUpdate(t, source, update{values: jsonValues(`{"PORT":"9000"}`)})
	first := receive(t, observed)
	if got, err := handle.String(); err != nil || got != "localhost:9000" {
		t.Fatalf("cached value got %q, %v; want localhost:9000", got, err)
	}
	batch := append(jsonValues(`{"PORT":"bad"}`), jsonValues(`{broken`)...)
	sendUpdate(t, source, update{values: batch})
	if err := receive(t, failures); err == nil {
		t.Fatal("invalid JSON update got nil; want decode error")
	}
	if got, err := Read[string](config, "PORT"); err != nil || got != "9000" {
		t.Fatalf("value after decode error got %q, %v; want 9000", got, err)
	}
	sendUpdate(t, source, update{values: jsonValues(`{"PORT":"${address}"}`)})
	if err := receive(t, failures); err == nil {
		t.Fatal("cyclic update got nil; want resolve error")
	}
	sendUpdate(t, source, update{values: jsonValues(`{"PORT":"10000"}`)})
	receive(t, observed)
	if got, err := first.String(); err != nil || got != "localhost:9000" {
		t.Fatalf("saved notice got %q, %v; want original snapshot", got, err)
	}
	if got, err := handle.String(); err != nil || got != "localhost:10000" {
		t.Fatalf("cached value got %q, %v; want localhost:10000", got, err)
	}
	value := config.Value("value")
	if err := config.Watch("value", func(_ string, value *Value) { observed <- value }); err != nil {
		t.Fatal(err)
	}
	sendUpdate(t, source, update{values: jsonValues(`{"value":12}`)})
	receive(t, observed)
	if got, err := value.Int(); err != nil || got != 12 {
		t.Fatalf("type change got %d, %v; want 12", got, err)
	}
	sendUpdate(t, source, update{values: jsonValues(`{"value":null}`)})
	receive(t, observed)
	if got := value.Load(); got != nil {
		t.Fatalf("null update got %v; want nil", got)
	}
}

func TestWatchReplacementRemovalAndReentry(t *testing.T) {
	source := newMemorySource(`{"parent":{"child":1},"other":0}`)
	config := loadForTest(t, WithSource(source))
	handle := config.Value("parent.child")
	observed := make(chan error, 1)
	if err := config.Watch("parent.child", func(string, *Value) { t.Error("replaced observer called") }); err != nil {
		t.Fatal(err)
	}
	if err := config.Watch("parent.child", func(key string, value *Value) {
		var scanned map[string]any
		if err := config.Scan(&scanned); err != nil {
			t.Error(err)
		}
		if err := config.Watch(key, nil); err != nil {
			t.Error(err)
		}
		_, err := value.Int()
		observed <- err
	}); err != nil {
		t.Fatal(err)
	}
	sendUpdate(t, source, update{values: jsonValues(`{"parent":"replaced"}`)})
	if err := receive(t, observed); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed child notice got %v; want ErrNotFound", err)
	}
	if _, err := handle.Int(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed cached child got %v; want ErrNotFound", err)
	}
	if err := config.Watch("missing", func(string, *Value) {}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Watch(missing) got %v; want ErrNotFound", err)
	}
}

func TestCloseWaitsAndIsIdempotent(t *testing.T) {
	source := newMemorySource(`{"value":0}`)
	config := New(WithSource(source))
	if err := config.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	if err := config.Watch("value", func(string, *Value) { close(started); <-release }); err != nil {
		t.Fatal(err)
	}
	sendUpdate(t, source, update{values: jsonValues(`{"value":1}`)})
	receive(t, started)
	closed := make(chan error, 1)
	go func() { closed <- config.Close() }()
	receive(t, source.stopped)
	select {
	case err := <-closed:
		t.Fatalf("Close returned before observer completed: %v", err)
	default:
	}
	close(release)
	if err := receive(t, closed); err != nil {
		t.Fatal(err)
	}
	if err := config.Close(); err != nil {
		t.Fatal(err)
	}
	if source.stops.Load() != 1 {
		t.Fatalf("Stop count got %d; want 1", source.stops.Load())
	}
	if err := config.Load(t.Context()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Load after Close got %v; want ErrClosed", err)
	}
	if err := config.Watch("value", nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("Watch after Close got %v; want ErrClosed", err)
	}
}

func TestCloseJoinsErrors(t *testing.T) {
	first := newMemorySource(`{}`)
	second := newMemorySource(`{}`)
	first.stopErr = errors.New("first stop")
	second.stopErr = errors.New("second stop")
	config := New(WithSource(first, second))
	if err := config.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	err := config.Close()
	if !errors.Is(err, first.stopErr) || !errors.Is(err, second.stopErr) {
		t.Fatalf("Close() got %v; want both errors", err)
	}
	if repeated := config.Close(); repeated != err {
		t.Fatalf("repeated Close got %v; want original error", repeated)
	}
}

func TestConcurrentSourcesAndReaders(t *testing.T) {
	const sourceCount = 4
	const updateCount = 20
	var sources []Source
	var memory []*memorySource
	for i := 0; i < sourceCount; i++ {
		source := newMemorySource(fmt.Sprintf(`{"key%d":0}`, i))
		sources = append(sources, source)
		memory = append(memory, source)
	}
	config := loadForTest(t, WithSource(sources...))
	complete := make(chan struct{})
	var count atomic.Int32
	for i := 0; i < sourceCount; i++ {
		if err := config.Watch(fmt.Sprintf("key%d", i), func(string, *Value) {
			if count.Add(1) == sourceCount*updateCount {
				close(complete)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	var readers sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				for key := 0; key < sourceCount; key++ {
					if _, err := config.Value(fmt.Sprintf("key%d", key)).Int(); err != nil {
						t.Error(err)
					}
				}
				var values map[string]any
				if err := config.Scan(&values); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	var writers sync.WaitGroup
	for i, source := range memory {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for value := 1; value <= updateCount; value++ {
				select {
				case source.updates <- update{values: jsonValues(fmt.Sprintf(`{"key%d":%d}`, i, value))}:
				case <-t.Context().Done():
					return
				}
			}
		}()
	}
	writers.Wait()
	receive(t, complete)
	close(stop)
	readers.Wait()
	for i := 0; i < sourceCount; i++ {
		got, err := Read[int](config, fmt.Sprintf("key%d", i))
		if err != nil || got != updateCount {
			t.Fatalf("Read(key%d) got %d, %v; want %d", i, got, err, updateCount)
		}
	}
}

func TestCanceledLoadAndZeroConfig(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var config Config
	if err := config.Load(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Load(canceled) got %v; want canceled", err)
	}
	if err := config.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := config.Scan(&data); err != nil || len(data) != 0 {
		t.Fatalf("Scan zero config got %v, %v; want empty object", data, err)
	}
	if err := config.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestProtobufScan(t *testing.T) {
	config := loadForTest(t, WithSource(newMemorySource(`{"timeout":"1.250s"}`)))
	var duration durationpb.Duration
	if err := config.Value("timeout").Scan(&duration); err != nil {
		t.Fatal(err)
	}
	if got := duration.AsDuration(); got != 1250*time.Millisecond {
		t.Fatalf("protobuf duration got %v; want 1.25s", got)
	}
}

func TestWatcherErrorAndCancelDuringRetry(t *testing.T) {
	source := newMemorySource(`{}`)
	failures := make(chan error, 1)
	config := loadForTest(t, WithSource(source), WithErrorFunc(func(err error) { failures <- err }))
	failure := errors.New("temporary watcher error")
	sendUpdate(t, source, update{err: failure})
	if err := receive(t, failures); !errors.Is(err, failure) {
		t.Fatalf("watch error got %v; want sentinel", err)
	}
	if err := config.Close(); err != nil {
		t.Fatal(err)
	}
	if source.stops.Load() != 1 {
		t.Fatalf("Stop count got %d; want 1", source.stops.Load())
	}
}

func TestConcurrentLoadAndClose(t *testing.T) {
	source := newMemorySource(`{"key":1}`)
	config := New(WithSource(source))
	var workers sync.WaitGroup
	for i := 0; i < 16; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if i%2 == 0 {
				if err := config.Load(t.Context()); err != nil && !errors.Is(err, ErrClosed) {
					t.Error(err)
				}
				return
			}
			if err := config.Close(); err != nil {
				t.Error(err)
			}
		}()
	}
	workers.Wait()
	if source.loads.Load() != source.stops.Load() || source.loads.Load() > 1 {
		t.Fatalf("concurrent lifecycle got loads=%d, stops=%d; want equal counts at most one", source.loads.Load(), source.stops.Load())
	}
}

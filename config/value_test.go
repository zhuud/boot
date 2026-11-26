package config

import (
	"errors"
	"math"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestValueConversions(t *testing.T) {
	tests := []struct {
		name    string
		input   any
		want    int64
		wantErr bool
	}{
		{name: "int", input: 12, want: 12}, {name: "int8", input: int8(12), want: 12}, {name: "uint64", input: uint64(12), want: 12},
		{name: "float", input: 12.9, want: 12}, {name: "string", input: "12", want: 12}, {name: "duration", input: time.Duration(12), want: 12},
		{name: "overflow", input: uint64(math.MaxUint64), wantErr: true}, {name: "float overflow", input: float64(0x1p63), wantErr: true},
		{name: "negative boundary", input: float64(-0x1p63), want: math.MinInt64}, {name: "nan", input: math.NaN(), wantErr: true},
		{name: "infinity", input: math.Inf(1), wantErr: true}, {name: "bad text", input: "bad", wantErr: true}, {name: "null", input: nil, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			value := newValue(tt.input, nil)
			got, err := value.Int()
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Fatalf("Int(%v) got %d, %v; want %d, error=%v", tt.input, got, err, tt.want, tt.wantErr)
			}
		})
	}
	for _, input := range []any{true, "true", "1", 1, float64(1)} {
		got, err := newValue(input, nil).Bool()
		if err != nil || !got {
			t.Fatalf("Bool(%v) got %v, %v; want true", input, got, err)
		}
	}
	for _, input := range []any{float32(1.5), 1.5, "1.5"} {
		got, err := newValue(input, nil).Float()
		if err != nil || got != 1.5 {
			t.Fatalf("Float(%v) got %v, %v; want 1.5", input, got, err)
		}
	}
	for _, input := range []any{int64(500000000), "500000000", "500ms"} {
		got, err := newValue(input, nil).Duration()
		if err != nil || got != 500*time.Millisecond {
			t.Fatalf("Duration(%v) got %v, %v; want 500ms", input, got, err)
		}
	}
}

func TestValueOwnershipAndMissing(t *testing.T) {
	input := map[string]any{"list": []any{map[string]any{"name": "boot"}}, "bytes": []byte("test")}
	var value Value
	value.Store(input)
	input["list"].([]any)[0].(map[string]any)["name"] = "changed"
	cloned := value.Load().(map[string]any)
	cloned["bytes"].([]byte)[0] = 'x'
	members, err := value.Map()
	if err != nil {
		t.Fatal(err)
	}
	list, err := members["list"].Slice()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := list[0].Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got["name"] != "boot" {
		t.Fatalf("nested ownership got %v; want boot", got)
	}
	if got := value.Load().(map[string]any)["bytes"]; !reflect.DeepEqual(got, []byte("test")) {
		t.Fatalf("byte ownership got %v; want test", got)
	}
	missing := newValue(nil, ErrNotFound)
	_, boolErr := missing.Bool()
	_, intErr := missing.Int()
	_, floatErr := missing.Float()
	_, stringErr := missing.String()
	_, durationErr := missing.Duration()
	_, sliceErr := missing.Slice()
	_, mapErr := missing.Map()
	scanErr := missing.Scan(&got)
	for _, err := range []error{boolErr, intErr, floatErr, stringErr, durationErr, sliceErr, mapErr, scanErr} {
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing conversion got %v; want ErrNotFound", err)
		}
	}
	value.Store(nil)
	if err := value.Scan(&got); err != nil || got != nil {
		t.Fatalf("null Scan got %v, %v; want nil", got, err)
	}
	if err := value.Scan(nil); err == nil {
		t.Fatal("nil Scan target got nil; want error")
	}
}

func TestReadNamedTypesAndOverflow(t *testing.T) {
	type port int16
	config := loadForTest(t, WithSource(newMemorySource(`{"port":"8080","large":128,"duration":"2s"}`)))
	got, err := Read[port](config, "port")
	if err != nil || got != 8080 {
		t.Fatalf("Read[port] got %d, %v; want 8080", got, err)
	}
	if got, err := Read[int8](config, "large"); err == nil || got != 0 {
		t.Fatalf("Read[int8] overflow got %d, %v; want zero and error", got, err)
	}
	if got, err := Read[time.Duration](config, "duration"); err != nil || got != 2*time.Second {
		t.Fatalf("Read[Duration] got %v, %v; want 2s", got, err)
	}
}

func TestValueConcurrentStore(t *testing.T) {
	var value Value
	var workers sync.WaitGroup
	for i := 0; i < 4; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := 0; j < 100; j++ {
				value.Store(j)
				value.Load()
				if _, err := value.Int(); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	workers.Wait()
}

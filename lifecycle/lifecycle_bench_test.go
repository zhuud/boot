package lifecycle

import (
	"context"
	"testing"
)

func BenchmarkCleanup_SyncHooks(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		lifecycle := New(WithPhaseDelay(0))
		lifecycle.Register(noop)
		lifecycle.Register(noop)
		lifecycle.Register(noop)
		if err := lifecycle.Cleanup(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCleanup_AsyncHooks(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		lifecycle := New(WithPhaseDelay(0))
		lifecycle.Register(noop, Async())
		lifecycle.Register(noop, Async())
		lifecycle.Register(noop, Drain(), Async())
		if err := lifecycle.Cleanup(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}

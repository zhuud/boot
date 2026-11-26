package config

import "testing"

func BenchmarkValueInt(b *testing.B) {
	value := newValue(int64(8080), nil)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := value.Int(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCachedValue(b *testing.B) {
	config := New()
	config.publish(map[string]any{"server": map[string]any{"port": 8080}})
	config.Value("server.port")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := config.Value("server.port").Int(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRead(b *testing.B) {
	config := New()
	config.publish(map[string]any{"port": 8080})
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Read[int](config, "port"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkApply(b *testing.B) {
	reader := &reader{options: configOptions{decoder: defaultDecoder, resolver: defaultResolver, merge: defaultMerge}}
	values := jsonValues(`{"server":{"port":8080,"host":"localhost"},"address":"${server.host}:${server.port}"}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := reader.apply(values); err != nil {
			b.Fatal(err)
		}
	}
}

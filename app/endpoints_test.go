package app

import (
	"slices"
	"testing"
)

// TestEndpoints 验证地址按序追加，配置、应用和上下文不共享可写切片。
func TestEndpoints(t *testing.T) {
	const httpAddr, grpcAddr = "http://orders:8080", "grpc://orders:9090"
	input := []string{httpAddr}
	option := WithEndpoints(input...)
	input[0] = "changed"
	var a App
	option(&a.config)
	WithEndpoints(grpcAddr)(&a.config)
	info := a.Info()
	ctx := NewContext(t.Context(), info)
	info.Endpoints[0] = "changed"
	fromCtx, ok := FromContext(ctx)
	want := []string{httpAddr, grpcAddr}
	if !ok || !slices.Equal(fromCtx.Endpoints, want) || !slices.Equal(a.Info().Endpoints, want) {
		t.Fatalf("endpoints: context=%v app=%v; want %v", fromCtx.Endpoints, a.Info().Endpoints, want)
	}
	fromCtx.Endpoints[1] = "changed"
	again, _ := FromContext(ctx)
	if !slices.Equal(again.Endpoints, want) {
		t.Fatalf("second read = %v; want %v", again.Endpoints, want)
	}
}

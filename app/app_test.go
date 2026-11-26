package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/zhuud/boot/lifecycle"
)

// TestOptionSnapshots 验证创建选项后修改调用方集合不会改变配置，且不同实例不共享 map。
func TestOptionSnapshots(t *testing.T) {
	metadata := map[string]string{"service": "original"}
	hook := lifecycle.Hook(func(context.Context) error { return nil })
	servers := []Server{nil, ServerFuncs{Name: "worker"}}
	signals := []os.Signal{nil, os.Interrupt}
	options := []Option{WithMetadata(metadata), WithSignals(signals...), WithServers(servers...), WithBeforeStart(hook, nil), WithAfterStart(hook), WithBeforeStop(hook), WithAfterStop(hook)}
	signals[1] = nil
	servers[1] = nil
	metadata["service"] = "changed"
	var config, other config
	for _, option := range options {
		option(&config)
		option(&other)
	}
	other.info.Metadata["service"] = "other instance"
	if !slices.Equal(config.signals, []os.Signal{os.Interrupt}) {
		t.Errorf("signals = %v; want [interrupt]", config.signals)
	}
	if got := config.info.Metadata["service"]; got != "original" {
		t.Errorf("WithMetadata = %q; want original", got)
	}
	if len(config.servers) != 1 || config.servers[0] == nil || len(config.beforeStart) != 1 {
		t.Fatalf("servers = %d, beforeStart = %d; want 1, 1", len(config.servers), len(config.beforeStart))
	}
}

// TestWithSignals 验证默认信号、首次替换、后续累加和显式禁用。
func TestWithSignals(t *testing.T) {
	tests := []struct {
		name    string
		options []Option
		want    []os.Signal
	}{
		{name: "default", want: []os.Signal{syscall.SIGINT, syscall.SIGTERM}},
		{name: "replace", options: []Option{WithSignals(os.Interrupt)}, want: []os.Signal{os.Interrupt}},
		{name: "accumulate", options: []Option{WithSignals(os.Interrupt), WithSignals(syscall.SIGTERM)}, want: []os.Signal{os.Interrupt, syscall.SIGTERM}},
		{name: "disable", options: []Option{WithSignals()}, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := New(tt.options...).signals; !slices.Equal(got, tt.want) {
				t.Errorf("signals = %v; want %v", got, tt.want)
			}
		})
	}
}

// TestRunFailureStillCleansUp 验证启动钩子失败后仍执行清理钩子，两类错误都返回。
func TestRunFailureStillCleansUp(t *testing.T) {
	startup, cleanup := errors.New("startup"), errors.New("cleanup")
	app := New(WithSignals(), WithBeforeStart(func(context.Context) error { return startup }), WithAfterStop(func(context.Context) error { return cleanup }))
	err := app.Run(t.Context())
	if !errors.Is(err, startup) || !errors.Is(err, cleanup) {
		t.Fatalf("Run = %v; want startup and cleanup errors", err)
	}
}

// TestRunCleanedUp 验证生命周期提前清理后不能启动 App。
func TestRunCleanedUp(t *testing.T) {
	app := New(WithSignals())
	if err := app.Lifecycle().Cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := app.Run(t.Context()); !errors.Is(err, ErrCleanedUp) {
		t.Fatalf("Run = %v; want ErrCleanedUp", err)
	}
}

// TestRunAlreadyRun 验证同一实例第二次 Run 返回 ErrAlreadyRun。
func TestRunAlreadyRun(t *testing.T) {
	app := New(WithSignals())
	app.Stop()
	if err := app.Run(t.Context()); err != nil {
		t.Fatalf("first Run = %v; want nil", err)
	}
	if err := app.Run(t.Context()); !errors.Is(err, ErrAlreadyRun) {
		t.Fatalf("second Run = %v; want ErrAlreadyRun", err)
	}
}

// TestRunStopBeforeRun 验证 Run 前 Stop 会跳过启动钩子，正常返回并执行清理。
func TestRunStopBeforeRun(t *testing.T) {
	var started, cleaned bool
	app := New(WithSignals(),
		WithBeforeStart(func(context.Context) error { started = true; return nil }),
		WithAfterStop(func(context.Context) error { cleaned = true; return nil }))
	app.Stop()
	if err := app.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v; want nil", err)
	}
	if started || !cleaned {
		t.Fatalf("beforeStart = %v, afterStop = %v; want false, true", started, cleaned)
	}
}

// TestRunStopDuringStart 验证停止请求打断阻塞中的启动钩子时 Run 正常返回。
func TestRunStopDuringStart(t *testing.T) {
	entered := make(chan struct{})
	app := New(WithSignals(), WithBeforeStart(func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}))
	go func() { <-entered; app.Stop() }()
	if err := app.Run(t.Context()); err != nil {
		t.Fatalf("Run = %v; want nil", err)
	}
}

// TestStartError 验证停止请求只丢弃取消原因，真实失败和启动超时仍然返回。
func TestStartError(t *testing.T) {
	failure := errors.New("migrate")
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	tests := []struct {
		name    string
		ctx     context.Context
		err     error
		wantNil bool
	}{
		{name: "stopped canceled", ctx: stopped, err: context.Canceled, wantNil: true},
		{name: "stopped joined canceled", ctx: stopped, err: errors.Join(context.Canceled, fmt.Errorf("hook: %w", context.Canceled)), wantNil: true},
		{name: "stopped real failure", ctx: stopped, err: errors.Join(failure, context.Canceled)},
		{name: "running canceled", ctx: t.Context(), err: context.Canceled},
		{name: "start timeout", ctx: t.Context(), err: context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := startError(tt.ctx, "before start", tt.err)
			if (got == nil) != tt.wantNil {
				t.Fatalf("startError(%v) = %v; want nil %v", tt.err, got, tt.wantNil)
			}
			if got != nil && !errors.Is(got, tt.err) {
				t.Fatalf("startError(%v) = %v; want wrapped input", tt.err, got)
			}
		})
	}
}

// TestRunParentContextCanceled 验证父 Context 已结束时视为停止请求而非启动失败。
func TestRunParentContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	app := New(WithSignals(), WithBeforeStart(func(ctx context.Context) error { return ctx.Err() }))
	if err := app.Run(ctx); err != nil {
		t.Fatalf("Run = %v; want nil", err)
	}
}

// TestRunStartTimeout 验证启动预算耗尽时返回带阶段名的超时错误。
func TestRunStartTimeout(t *testing.T) {
	app := New(WithSignals(), WithStartTimeout(20*time.Millisecond), WithBeforeStart(func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}))
	err := app.Run(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "before start") {
		t.Fatalf("Run = %v; want before start deadline exceeded", err)
	}
}

// TestRunWaitsReadiness 验证 AfterStart 等待 Readier 就绪，Ready 在启动完成后为 true、停止后为 false。
func TestRunWaitsReadiness(t *testing.T) {
	server := newReadyServer("http")
	afterStart := make(chan struct{})
	app := New(WithSignals(), WithServers(server), WithAfterStart(func(context.Context) error { close(afterStart); return nil }))
	result := make(chan error, 1)
	go func() { result <- app.Run(t.Context()) }()

	waitClosed(t, server.started, "server start")
	select {
	case <-afterStart:
		t.Fatal("AfterStart ran before server ready")
	case <-time.After(20 * time.Millisecond):
	}
	if app.Ready() {
		t.Fatal("Ready = true before server ready; want false")
	}
	close(server.ready)
	waitClosed(t, afterStart, "AfterStart")
	waitFor(t, app.Ready, "Ready")

	app.Stop()
	if err := <-result; err != nil {
		t.Fatalf("Run = %v; want nil", err)
	}
	waitClosed(t, server.stopCalled, "server stop")
	if app.Ready() {
		t.Fatal("Ready = true after stop; want false")
	}
}

// TestRunReadinessTimeout 验证 Readier 未在启动预算内就绪时返回带服务名的超时错误，并停止已派发的服务。
func TestRunReadinessTimeout(t *testing.T) {
	server := newReadyServer("http")
	app := New(WithSignals(), WithStartTimeout(20*time.Millisecond), WithServers(server))
	err := app.Run(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "wait server http ready") {
		t.Fatalf("Run = %v; want wait server http ready deadline exceeded", err)
	}
	waitClosed(t, server.stopCalled, "server stop")
}

// TestServerExitStopsApp 验证 Server 在停止请求前返回、出错或 panic 都会停止 App 并返回带服务名的错误。
func TestServerExitStopsApp(t *testing.T) {
	failure := errors.New("bind: address already in use")
	tests := []struct {
		name     string
		start    func(context.Context) error
		wantErr  error
		wantText string
	}{
		{name: "nil return", start: func(context.Context) error { return nil }, wantErr: ErrServerExited, wantText: "start server worker"},
		{name: "error", start: func(context.Context) error { return failure }, wantErr: failure, wantText: "start server worker"},
		{name: "panic", start: func(context.Context) error { panic("boom") }, wantText: "start server worker: panic: boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			other := newBlockingServer("other")
			app := New(WithSignals(), WithServers(ServerFuncs{Name: "worker", StartFunc: tt.start}, other))
			err := app.Run(t.Context())
			if err == nil || (tt.wantErr != nil && !errors.Is(err, tt.wantErr)) || !strings.Contains(err.Error(), tt.wantText) {
				t.Fatalf("Run = %v; want %v containing %q", err, tt.wantErr, tt.wantText)
			}
			waitClosed(t, other.stopCalled, "other server stop")
		})
	}
}

// TestServerStopError 验证 Stop 错误带服务名返回，Start 因取消返回不计为错误。
func TestServerStopError(t *testing.T) {
	failure := errors.New("drain connections")
	server := newBlockingServer("web")
	server.stopErr = failure
	app := New(WithSignals(), WithServers(server), WithAfterStart(func(context.Context) error { return nil }))
	go func() { <-server.started; app.Stop() }()
	err := app.Run(t.Context())
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "stop server web") || errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v; want only stop server web error", err)
	}
}

// TestDrainDelay 验证就绪过的 App 在没有 Drain 钩子时也会先撤销就绪、等待摘流，再停止 Server。
func TestDrainDelay(t *testing.T) {
	const delay = 50 * time.Millisecond
	var app *App
	var readyAtStop bool
	server := newBlockingServer("http")
	server.onStop = func() { readyAtStop = app.Ready() }
	app = New(WithSignals(), WithDrainDelay(delay), WithServers(server))
	result := make(chan error, 1)
	go func() { result <- app.Run(t.Context()) }()
	waitFor(t, app.Ready, "Ready")

	stoppedAt := time.Now()
	app.Stop()
	if err := <-result; err != nil {
		t.Fatalf("Run = %v; want nil", err)
	}
	if elapsed := server.stopAt.Sub(stoppedAt); elapsed < delay {
		t.Errorf("server stopped %v after Stop; want >= %v", elapsed, delay)
	}
	if readyAtStop {
		t.Error("Ready = true when server stopped; want false")
	}
}

// TestExternalCleanupStopsRun 验证外部直接清理 Lifecycle 时 Run 退出等待并停止 Server。
func TestExternalCleanupStopsRun(t *testing.T) {
	server := newBlockingServer("http")
	app := New(WithSignals(), WithServers(server))
	result := make(chan error, 1)
	go func() { result <- app.Run(t.Context()) }()
	waitFor(t, app.Ready, "Ready")

	if err := app.Lifecycle().Cleanup(t.Context()); err != nil {
		t.Fatalf("Cleanup = %v; want nil", err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("Run = %v; want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return after external cleanup")
	}
	if app.Ready() {
		t.Fatal("Ready = true after cleanup; want false")
	}
}

// TestCommandRunE 验证 Cobra 命令 Context 传入 App.Run，root 名称和版本成为默认应用信息。
func TestCommandRunE(t *testing.T) {
	failure := errors.New("startup hook")
	var got Info
	leaf := &cobra.Command{Use: "serve", RunE: RunE(func(command *cobra.Command, args []string) ([]Option, error) {
		if !slices.Equal(args, []string{"api"}) {
			t.Fatalf("args = %v; want [api]", args)
		}
		return []Option{WithSignals(), WithBeforeStart(func(ctx context.Context) error {
			got, _ = FromContext(ctx)
			return failure
		})}, nil
	})}
	root := NewCommand(CommandConfig{Name: "orders", Version: "1.2.3", Commands: []*cobra.Command{nil, leaf}})
	root.SetArgs([]string{"serve", "api"})
	if err := root.ExecuteContext(t.Context()); !errors.Is(err, failure) {
		t.Fatalf("Execute = %v; want startup hook error", err)
	}
	if got.Name != "orders" || got.Version != "1.2.3" {
		t.Fatalf("Info = %q %q; want orders 1.2.3", got.Name, got.Version)
	}
}

// TestCommandRunEOverride 验证 build 返回的 Option 覆盖 root 提供的默认名称。
func TestCommandRunEOverride(t *testing.T) {
	failure := errors.New("startup hook")
	var got Info
	leaf := &cobra.Command{Use: "serve", RunE: RunE(func(*cobra.Command, []string) ([]Option, error) {
		return []Option{WithSignals(), WithName("orders-api"), WithBeforeStart(func(ctx context.Context) error {
			got, _ = FromContext(ctx)
			return failure
		})}, nil
	})}
	root := NewCommand(CommandConfig{Name: "orders", Commands: []*cobra.Command{leaf}})
	root.SetArgs([]string{"serve"})
	if err := root.ExecuteContext(t.Context()); !errors.Is(err, failure) {
		t.Fatalf("Execute = %v; want startup hook error", err)
	}
	if got.Name != "orders-api" {
		t.Fatalf("Info.Name = %q; want orders-api", got.Name)
	}
}

// TestContextMetadataSnapshot 验证 Context 中的应用元数据不会泄露内部 map。
func TestContextMetadataSnapshot(t *testing.T) {
	metadata := map[string]string{"name": "original"}
	ctx := NewContext(t.Context(), Info{Metadata: metadata})
	metadata["name"] = "input changed"
	first, ok := FromContext(ctx)
	if !ok || first.Metadata["name"] != "original" {
		t.Fatalf("FromContext = %v, %v; want original", first, ok)
	}
	first.Metadata["name"] = "reader changed"
	second, _ := FromContext(ctx)
	if second.Metadata["name"] != "original" {
		t.Fatalf("second read = %v; want original", second.Metadata)
	}
}

// blockingServer 阻塞到 Start 的 ctx 取消，并记录 Stop 调用。
type blockingServer struct {
	name       string
	started    chan struct{}
	stopCalled chan struct{}
	stopErr    error
	onStop     func()
	stopAt     time.Time
	stopOnce   sync.Once
}

func newBlockingServer(name string) *blockingServer {
	return &blockingServer{name: name, started: make(chan struct{}), stopCalled: make(chan struct{})}
}

// String 返回服务名。
func (server *blockingServer) String() string { return server.name }

// Start 阻塞到 ctx 取消。
func (server *blockingServer) Start(ctx context.Context) error {
	close(server.started)
	<-ctx.Done()
	return ctx.Err()
}

// Stop 记录调用时刻并返回预设错误。
func (server *blockingServer) Stop(context.Context) error {
	server.stopOnce.Do(func() {
		server.stopAt = time.Now()
		if server.onStop != nil {
			server.onStop()
		}
		close(server.stopCalled)
	})
	return server.stopErr
}

// readyServer 在测试关闭 ready 后才算就绪。
type readyServer struct {
	*blockingServer
	ready chan struct{}
}

func newReadyServer(name string) *readyServer {
	return &readyServer{blockingServer: newBlockingServer(name), ready: make(chan struct{})}
}

// Ready 返回就绪通道。
func (server *readyServer) Ready() <-chan struct{} { return server.ready }

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatalf("%s not observed within 1s", what)
	}
}

func waitFor(t *testing.T, condition func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("%s not true within 1s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

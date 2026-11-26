//go:build unix

package app

import (
	"os"
	"syscall"
	"testing"
	"time"
)

// TestRunSignalStops 验证收到配置的信号后 Run 优雅停止并正常返回。
func TestRunSignalStops(t *testing.T) {
	server := newBlockingServer("http")
	app := New(WithSignals(syscall.SIGUSR1), WithServers(server))
	result := make(chan error, 1)
	go func() { result <- app.Run(t.Context()) }()
	waitFor(t, app.Ready, "Ready")

	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("Run = %v; want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return after SIGUSR1")
	}
	waitClosed(t, server.stopCalled, "server stop")
}

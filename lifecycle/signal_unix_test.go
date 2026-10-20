//go:build unix

package lifecycle

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const waitChildEnv = "BOOT_LIFECYCLE_WAIT"

func TestWait_RunsCleanupOnSignal(t *testing.T) {
	if os.Getenv(waitChildEnv) == "1" {
		runWaitChild(syscall.SIGUSR1)
		return
	}
	t.Parallel()
	runWaitParent(t, syscall.SIGUSR1)
}

func TestWait_EmptySignalsUseDefault(t *testing.T) {
	if os.Getenv(waitChildEnv) == "1" {
		runWaitChild()
		return
	}
	t.Parallel()
	runWaitParent(t, syscall.SIGTERM)
}

func runWaitChild(signals ...os.Signal) {
	lifecycle := New(WithPhaseDelay(0), WithTimeout(2*time.Second))
	SetDefault(lifecycle)
	var runs atomic.Int32
	Register(func(context.Context) error {
		runs.Add(1)
		return nil
	})
	// 先占住信号，避免 Wait 完成 Notify 之前默认动作把子进程杀掉。
	watched := signals
	if len(watched) == 0 {
		watched = DefaultSignals
	}
	caught := make(chan os.Signal, 1)
	signal.Notify(caught, watched...)
	fmt.Println("ready")
	if err := Wait(signals...); err != nil || runs.Load() != 1 {
		fmt.Fprintf(os.Stderr, "wait err=%v runs=%d\n", err, runs.Load())
		os.Exit(1)
	}
	os.Exit(0)
}

func runWaitParent(t *testing.T, signalToSend os.Signal) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), waitChildEnv+"=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	waited := make(chan struct{})
	go func() {
		exited <- cmd.Wait()
		close(waited)
	}()
	t.Cleanup(func() {
		select {
		case <-waited:
		default:
			_ = cmd.Process.Kill()
		}
	})

	ready := make(chan error, 1)
	go func() {
		reader := bufio.NewReader(stdout)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				ready <- err
				return
			}
			if line == "ready\n" {
				ready <- nil
				return
			}
		}
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-exited:
		t.Fatalf("child exited before ready: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("child not ready")
	}

	if err := cmd.Process.Signal(signalToSend); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("child: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("child did not exit after signal")
	}
}

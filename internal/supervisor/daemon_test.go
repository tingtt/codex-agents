package supervisor

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestDaemonReconnectResetsIdleShutdown(t *testing.T) {
	runtimeDirectory := filepath.Join(shortTempDir(t), "runtime")
	listener, err := ListenSecure(runtimeDirectory, uint32(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	const idleTimeout = 150 * time.Millisecond
	daemon := &Daemon{Listener: listener, IdleTimeout: idleTimeout}
	done := make(chan error, 1)
	go func() { done <- daemon.Serve(context.Background()) }()

	socketPath := filepath.Join(runtimeDirectory, SocketFilename)
	first, err := DialReady(context.Background(), socketPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(idleTimeout / 2)
	second, err := DialReady(context.Background(), socketPath)
	if err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		t.Fatalf("daemon exited while reconnected: %v", err)
	case <-time.After(idleTimeout):
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * idleTimeout):
		t.Fatal("daemon did not exit after final client disconnected")
	}
	if _, err := os.Lstat(socketPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket remains after idle shutdown: %v", err)
	}
}

func TestDaemonStaysAliveForManagedProcess(t *testing.T) {
	runtimeDirectory := filepath.Join(shortTempDir(t), "runtime")
	listener, err := ListenSecure(runtimeDirectory, uint32(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	const idleTimeout = 60 * time.Millisecond
	var active atomic.Bool
	active.Store(true)
	daemon := &Daemon{
		Listener:        listener,
		IdleTimeout:     idleTimeout,
		ActiveProcesses: active.Load,
	}
	done := make(chan error, 1)
	go func() { done <- daemon.Serve(context.Background()) }()
	if err := daemon.Shutdown(); !errors.Is(err, ErrActiveManagedProcesses) {
		t.Fatalf("Shutdown() error = %v, want ErrActiveManagedProcesses", err)
	}

	select {
	case err := <-done:
		t.Fatalf("daemon exited with an active managed process: %v", err)
	case <-time.After(2 * idleTimeout):
	}
	active.Store(false)
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, net.ErrClosed) {
			t.Fatal(err)
		}
	case <-time.After(3 * idleTimeout):
		t.Fatal("daemon did not exit after managed process became inactive")
	}
}

func TestDaemonCanRestartCleanlyAfterIdleShutdown(t *testing.T) {
	runtimeDirectory := filepath.Join(shortTempDir(t), "runtime")
	for cycle := range 5 {
		listener, err := ListenSecure(runtimeDirectory, uint32(os.Getuid()))
		if err != nil {
			t.Fatalf("restart cycle %d listen: %v", cycle, err)
		}
		daemon := &Daemon{Listener: listener, IdleTimeout: 20 * time.Millisecond}
		if err := daemon.Serve(context.Background()); err != nil {
			t.Fatalf("restart cycle %d serve: %v", cycle, err)
		}
		if _, err := os.Lstat(filepath.Join(runtimeDirectory, SocketFilename)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("restart cycle %d stale socket: %v", cycle, err)
		}
	}
}

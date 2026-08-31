//go:build darwin || linux

package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	startupLockFilename = "startup.lock"
	startupPollInterval = 10 * time.Millisecond
)

// StartDaemon starts a supervisor and returns only after it has bound its
// socket or definitively failed.
type StartDaemon func(context.Context) error

// ConnectOrStart returns a ready supervisor connection. Cross-process flock
// serialization ensures that concurrent clients invoke start at most once.
func ConnectOrStart(ctx context.Context, runtimeDirectory string, uid uint32, start StartDaemon) (*net.UnixConn, error) {
	if err := PrepareRuntimeDirectory(runtimeDirectory, uid); err != nil {
		return nil, err
	}
	socketPath := filepath.Join(runtimeDirectory, SocketFilename)
	if conn, err := DialReady(ctx, socketPath); err == nil {
		return conn, nil
	}

	lock, err := acquireStartupLock(ctx, filepath.Join(runtimeDirectory, startupLockFilename))
	if err != nil {
		return nil, err
	}
	defer releaseStartupLock(lock)

	if conn, err := DialReady(ctx, socketPath); err == nil {
		return conn, nil
	}
	if err := removeStaleSocket(socketPath, uid); err != nil {
		return nil, err
	}
	if err := start(ctx); err != nil {
		return nil, fmt.Errorf("start supervisor daemon: %w", err)
	}

	for {
		conn, err := DialReady(ctx, socketPath)
		if err == nil {
			return conn, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for supervisor ready: %w", ctx.Err())
		case <-time.After(startupPollInterval):
		}
	}
}

func acquireStartupLock(ctx context.Context, path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open supervisor startup lock: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("secure supervisor startup lock: %w", err)
	}

	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			_ = file.Close()
			return nil, fmt.Errorf("lock supervisor startup: %w", err)
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, fmt.Errorf("wait for supervisor startup lock: %w", ctx.Err())
		case <-time.After(startupPollInterval):
		}
	}
}

func releaseStartupLock(file *os.File) {
	_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
	_ = file.Close()
}

func removeStaleSocket(path string, uid uint32) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect stale supervisor socket: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refuse to replace non-socket supervisor endpoint: %s", path)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uid {
		return fmt.Errorf("refuse to replace supervisor socket with untrusted owner: %s", path)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove stale supervisor socket: %w", err)
	}
	return nil
}

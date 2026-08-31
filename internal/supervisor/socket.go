package supervisor

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

const (
	runtimeDirectoryMode os.FileMode = 0o700
	socketMode           os.FileMode = 0o600
	// SocketFilename is the stable supervisor endpoint name within the runtime directory.
	SocketFilename = "supervisor.sock"
)

var (
	// ErrInsecureRuntimeDirectory indicates that the runtime directory could be
	// accessed or replaced by another local user.
	ErrInsecureRuntimeDirectory = errors.New("insecure supervisor runtime directory")
	// ErrPeerUIDMismatch indicates that the connecting process has a different UID.
	ErrPeerUIDMismatch = errors.New("supervisor peer UID does not match")
)

type peerUIDReader func(*net.UnixConn) (uint32, error)

// SecureListener accepts only Unix socket clients owned by the daemon's UID.
type SecureListener struct {
	listener *net.UnixListener
	uid      uint32
	peerUID  peerUIDReader
}

// PrepareRuntimeDirectory creates or validates a private, current-user-owned
// directory. Existing directories are rejected rather than silently chmodded.
func PrepareRuntimeDirectory(path string, uid uint32) error {
	if path == "" {
		return fmt.Errorf("%w: empty path", ErrInsecureRuntimeDirectory)
	}

	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(path, runtimeDirectoryMode); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("create runtime directory: %w", err)
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return fmt.Errorf("inspect runtime directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", ErrInsecureRuntimeDirectory, path)
	}
	if info.Mode().Perm() != runtimeDirectoryMode {
		return fmt.Errorf("%w: %s has mode %04o", ErrInsecureRuntimeDirectory, path, info.Mode().Perm())
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%w: cannot determine owner of %s", ErrInsecureRuntimeDirectory, path)
	}
	if stat.Uid != uid {
		return fmt.Errorf("%w: %s is owned by UID %d", ErrInsecureRuntimeDirectory, path, stat.Uid)
	}
	return nil
}

// ListenSecure creates the supervisor socket without replacing an existing
// endpoint. The caller must prove a stale endpoint before removing it.
func ListenSecure(runtimeDirectory string, uid uint32) (*SecureListener, error) {
	if err := PrepareRuntimeDirectory(runtimeDirectory, uid); err != nil {
		return nil, err
	}

	socketPath := filepath.Join(runtimeDirectory, SocketFilename)
	if _, err := os.Lstat(socketPath); err == nil {
		return nil, fmt.Errorf("supervisor socket already exists: %s", socketPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect supervisor socket: %w", err)
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen on supervisor socket: %w", err)
	}
	if err := os.Chmod(socketPath, socketMode); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("secure supervisor socket: %w", err)
	}

	return &SecureListener{listener: listener, uid: uid, peerUID: platformPeerUID}, nil
}

// Addr returns the listener's Unix socket address.
func (l *SecureListener) Addr() net.Addr {
	return l.listener.Addr()
}

// Accept returns a same-UID client or rejects and closes the connection.
func (l *SecureListener) Accept() (*net.UnixConn, error) {
	conn, err := l.listener.AcceptUnix()
	if err != nil {
		return nil, err
	}
	uid, err := l.peerUID(conn)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read peer credentials: %w", err)
	}
	if uid != l.uid {
		_ = conn.Close()
		return nil, fmt.Errorf("%w: got UID %d, want UID %d", ErrPeerUIDMismatch, uid, l.uid)
	}
	return conn, nil
}

// Close closes the listener and removes its socket path through net.UnixListener.
func (l *SecureListener) Close() error {
	return l.listener.Close()
}

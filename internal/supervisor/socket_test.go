package supervisor

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPrepareRuntimeDirectoryCreatesPrivateDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime")
	if err := PrepareRuntimeDirectory(path, uint32(os.Getuid())); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := info.Mode().Perm(), os.FileMode(0o700); got != want {
		t.Fatalf("runtime directory mode = %04o, want %04o", got, want)
	}
}

func TestPrepareRuntimeDirectoryRejectsInsecureMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := PrepareRuntimeDirectory(path, uint32(os.Getuid())); !errors.Is(err, ErrInsecureRuntimeDirectory) {
		t.Fatalf("PrepareRuntimeDirectory() error = %v, want ErrInsecureRuntimeDirectory", err)
	}
}

func TestPrepareRuntimeDirectoryRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "runtime")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := PrepareRuntimeDirectory(path, uint32(os.Getuid())); !errors.Is(err, ErrInsecureRuntimeDirectory) {
		t.Fatalf("PrepareRuntimeDirectory() error = %v, want ErrInsecureRuntimeDirectory", err)
	}
}

func TestSecureListenerAcceptsSameUIDAndUsesPrivateSocket(t *testing.T) {
	runtimeDirectory := filepath.Join(shortTempDir(t), "runtime")
	listener, err := ListenSecure(runtimeDirectory, uint32(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	socketPath := filepath.Join(runtimeDirectory, SocketFilename)
	info, err := os.Lstat(socketPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := info.Mode().Perm(), os.FileMode(0o600); got != want {
		t.Fatalf("socket mode = %04o, want %04o", got, want)
	}

	accepted := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			err = conn.Close()
		}
		accepted <- err
	}()
	client, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-accepted; err != nil {
		t.Fatal(err)
	}
}

func TestSecureListenerRejectsDifferentUID(t *testing.T) {
	runtimeDirectory := filepath.Join(shortTempDir(t), "runtime")
	listener, err := ListenSecure(runtimeDirectory, uint32(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	listener.peerUID = func(*net.UnixConn) (uint32, error) {
		return uint32(os.Getuid() + 1), nil
	}

	accepted := make(chan error, 1)
	go func() {
		_, err := listener.Accept()
		accepted <- err
	}()
	client, err := net.DialUnix("unix", nil, listener.Addr().(*net.UnixAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := <-accepted; !errors.Is(err, ErrPeerUIDMismatch) {
		t.Fatalf("Accept() error = %v, want ErrPeerUIDMismatch", err)
	}
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	base := os.TempDir()
	if runtime.GOOS == "darwin" {
		// Darwin's Unix socket path limit is shorter than t.TempDir paths.
		base = "/private/tmp"
	}
	path, err := os.MkdirTemp(base, "ca-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(path); err != nil {
			t.Errorf("remove temporary directory: %v", err)
		}
	})
	return path
}

func TestListenSecureDoesNotReplaceExistingEndpoint(t *testing.T) {
	runtimeDirectory := filepath.Join(t.TempDir(), "runtime")
	if err := PrepareRuntimeDirectory(runtimeDirectory, uint32(os.Getuid())); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(runtimeDirectory, SocketFilename)
	if err := os.WriteFile(socketPath, []byte("owner"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenSecure(runtimeDirectory, uint32(os.Getuid())); err == nil {
		t.Fatal("ListenSecure() succeeded with an existing endpoint")
	}
	data, err := os.ReadFile(socketPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "owner" {
		t.Fatalf("existing endpoint content = %q, want owner", data)
	}
}

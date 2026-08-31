//go:build darwin || linux

package supervisor

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConnectOrStartSerializesTwentyClients(t *testing.T) {
	runtimeDirectory := filepath.Join(shortTempDir(t), "runtime")
	uid := uint32(os.Getuid())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var (
		starts   atomic.Int32
		listener *SecureListener
		serveWG  sync.WaitGroup
	)
	start := func(context.Context) error {
		starts.Add(1)
		created, err := ListenSecure(runtimeDirectory, uid)
		if err != nil {
			return err
		}
		listener = created
		serveWG.Add(1)
		go func() {
			defer serveWG.Done()
			for {
				conn, err := created.Accept()
				if err != nil {
					if errors.Is(err, net.ErrClosed) {
						return
					}
					continue
				}
				go func() {
					if AcceptHandshake(conn) == nil {
						_, _ = conn.Read(make([]byte, 1))
					}
					_ = conn.Close()
				}()
			}
		}()
		return nil
	}

	const clients = 20
	var clientsWG sync.WaitGroup
	errorsFound := make(chan error, clients)
	clientsWG.Add(clients)
	for range clients {
		go func() {
			defer clientsWG.Done()
			conn, err := ConnectOrStart(ctx, runtimeDirectory, uid, start)
			if err == nil {
				err = conn.Close()
			}
			errorsFound <- err
		}()
	}
	clientsWG.Wait()
	close(errorsFound)
	for err := range errorsFound {
		if err != nil {
			t.Errorf("ConnectOrStart() error = %v", err)
		}
	}
	if got := starts.Load(); got != 1 {
		t.Errorf("daemon starts = %d, want 1", got)
	}
	if listener != nil {
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		serveWG.Wait()
	}
}

func TestConnectOrStartDoesNotReplaceNonSocket(t *testing.T) {
	runtimeDirectory := filepath.Join(shortTempDir(t), "runtime")
	uid := uint32(os.Getuid())
	if err := PrepareRuntimeDirectory(runtimeDirectory, uid); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(runtimeDirectory, SocketFilename)
	if err := os.WriteFile(socketPath, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := ConnectOrStart(ctx, runtimeDirectory, uid, func(context.Context) error {
		t.Fatal("start called for untrusted endpoint")
		return nil
	})
	if err == nil {
		t.Fatal("ConnectOrStart() succeeded for non-socket endpoint")
	}
	data, readErr := os.ReadFile(socketPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(data) != "keep" {
		t.Fatalf("endpoint content = %q, want keep", data)
	}
}

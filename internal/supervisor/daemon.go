package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"
)

// Daemon serves authenticated, handshaken clients and exits after an idle
// interval only when it has neither clients nor managed processes.
type Daemon struct {
	Listener        *SecureListener
	IdleTimeout     time.Duration
	ActiveProcesses func() bool
	HandleClient    func(context.Context, *net.UnixConn)
}

type acceptResult struct {
	conn *net.UnixConn
	err  error
}

// Shutdown closes an idle daemon listener but refuses to orphan managed children.
func (daemon *Daemon) Shutdown() error {
	if daemon.Listener == nil {
		return errors.New("supervisor daemon requires a listener")
	}
	if daemon.hasActiveProcesses() {
		return ErrActiveManagedProcesses
	}
	return daemon.Listener.Close()
}

// Serve runs until idle shutdown, context cancellation, or listener failure.
func (daemon *Daemon) Serve(ctx context.Context) error {
	if daemon.Listener == nil {
		return errors.New("supervisor daemon requires a listener")
	}
	if daemon.IdleTimeout <= 0 {
		return errors.New("supervisor daemon requires a positive idle timeout")
	}
	defer daemon.Listener.Close()

	accepted := make(chan acceptResult, 1)
	clientDone := make(chan struct{}, 1)
	go acceptConnections(daemon.Listener, accepted)

	activeClients := 0
	idleTimer := time.NewTimer(daemon.IdleTimeout)
	defer idleTimer.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-accepted:
			if result.err != nil {
				if errors.Is(result.err, net.ErrClosed) {
					return nil
				}
				if errors.Is(result.err, ErrPeerUIDMismatch) {
					continue
				}
				return fmt.Errorf("accept supervisor client: %w", result.err)
			}
			activeClients++
			stopTimer(idleTimer)
			go daemon.serveClient(ctx, result.conn, clientDone)
		case <-clientDone:
			activeClients--
			if activeClients == 0 {
				resetTimer(idleTimer, daemon.IdleTimeout)
			}
		case <-idleTimer.C:
			if activeClients == 0 && !daemon.hasActiveProcesses() {
				return nil
			}
			resetTimer(idleTimer, daemon.IdleTimeout)
		}
	}
}

func acceptConnections(listener *SecureListener, accepted chan<- acceptResult) {
	for {
		conn, err := listener.Accept()
		accepted <- acceptResult{conn: conn, err: err}
		if err != nil && errors.Is(err, net.ErrClosed) {
			return
		}
	}
}

func (daemon *Daemon) serveClient(ctx context.Context, conn *net.UnixConn, done chan<- struct{}) {
	defer func() {
		_ = conn.Close()
		done <- struct{}{}
	}()
	if err := AcceptHandshake(conn); err != nil {
		return
	}
	if daemon.HandleClient != nil {
		daemon.HandleClient(ctx, conn)
		return
	}
	buffer := make([]byte, 1)
	_, _ = conn.Read(buffer)
}

func (daemon *Daemon) hasActiveProcesses() bool {
	return daemon.ActiveProcesses != nil && daemon.ActiveProcesses()
}

func stopTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

func resetTimer(timer *time.Timer, duration time.Duration) {
	stopTimer(timer)
	timer.Reset(duration)
}

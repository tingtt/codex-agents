package supervisor

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/tingtt/codex-agents/internal/protocol"
)

const handshakeTimeout = 2 * time.Second

// DialReady connects to a supervisor and completes the protocol-major handshake.
// A socket that accepts connections but cannot reply Ready is not considered live.
func DialReady(ctx context.Context, socketPath string) (*net.UnixConn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, err
	}
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("supervisor connection is %T, want Unix socket", conn)
	}

	deadline := time.Now().Add(handshakeTimeout)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	if err := unixConn.SetDeadline(deadline); err != nil {
		_ = unixConn.Close()
		return nil, fmt.Errorf("set handshake deadline: %w", err)
	}
	if err := writeControl(unixConn, protocol.ControlMessage{
		Type:          protocol.MessageHello,
		ProtocolMajor: protocol.ProtocolMajor,
	}); err != nil {
		_ = unixConn.Close()
		return nil, err
	}
	message, err := readControl(unixConn)
	if err != nil {
		_ = unixConn.Close()
		return nil, err
	}
	if message.Type != protocol.MessageReady {
		_ = unixConn.Close()
		return nil, fmt.Errorf("handshake response type = %q, want %q", message.Type, protocol.MessageReady)
	}
	if err := unixConn.SetDeadline(time.Time{}); err != nil {
		_ = unixConn.Close()
		return nil, fmt.Errorf("clear handshake deadline: %w", err)
	}
	return unixConn, nil
}

// AcceptHandshake verifies a client Hello and acknowledges protocol readiness.
func AcceptHandshake(conn *net.UnixConn) error {
	if err := conn.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return fmt.Errorf("set handshake deadline: %w", err)
	}
	message, err := readControl(conn)
	if err != nil {
		return err
	}
	if message.Type != protocol.MessageHello {
		return fmt.Errorf("handshake request type = %q, want %q", message.Type, protocol.MessageHello)
	}
	if err := writeControl(conn, protocol.ControlMessage{
		Type:          protocol.MessageReady,
		ProtocolMajor: protocol.ProtocolMajor,
	}); err != nil {
		return err
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return fmt.Errorf("clear handshake deadline: %w", err)
	}
	return nil
}

func writeControl(conn *net.UnixConn, message protocol.ControlMessage) error {
	frame, err := protocol.EncodeControl(message)
	if err != nil {
		return err
	}
	if err := protocol.NewEncoder(conn).WriteFrame(frame); err != nil {
		return fmt.Errorf("write control frame: %w", err)
	}
	return nil
}

func readControl(conn *net.UnixConn) (protocol.ControlMessage, error) {
	frame, err := protocol.NewDecoder(conn).ReadFrame()
	if err != nil {
		return protocol.ControlMessage{}, fmt.Errorf("read control frame: %w", err)
	}
	message, err := protocol.DecodeControl(frame)
	if err != nil {
		return protocol.ControlMessage{}, err
	}
	return message, nil
}

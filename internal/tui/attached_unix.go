//go:build darwin || linux

package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	clientapi "github.com/tingtt/codex-agents/internal/client"
	"github.com/tingtt/codex-agents/internal/protocol"
	"github.com/tingtt/codex-agents/internal/session"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

const (
	attachedPollInterval   = 25 * time.Millisecond
	attachedRequestTimeout = 5 * time.Second
	resetTerminalModes     = "\x1b[<u\x1b[>4;0m\x1b[0m\x1b[?25h\x1b[?1049l"
)

// AttachedTerminal is a Bubble Tea ExecCommand that owns the physical TTY
// only while one supervisor-managed PTY is attached.
type AttachedTerminal struct {
	supervisor SupervisorAPI
	selected   session.Session
	initial    protocol.TerminalSize
	stdin      io.Reader
	stdout     io.Writer
	stderr     io.Writer
	now        func() time.Time
}

func NewAttachedTerminal(supervisor SupervisorAPI, selected session.Session, size protocol.TerminalSize) *AttachedTerminal {
	return &AttachedTerminal{supervisor: supervisor, selected: selected, initial: size, now: time.Now}
}

func (terminal *AttachedTerminal) SetStdin(reader io.Reader)  { terminal.stdin = reader }
func (terminal *AttachedTerminal) SetStdout(writer io.Writer) { terminal.stdout = writer }
func (terminal *AttachedTerminal) SetStderr(writer io.Writer) { terminal.stderr = writer }

func (terminal *AttachedTerminal) Run() error {
	input, ok := terminal.stdin.(*os.File)
	if !ok || !term.IsTerminal(int(input.Fd())) {
		return errors.New("attached terminal input must be a TTY")
	}
	if terminal.stdout == nil {
		return errors.New("attached terminal output is unavailable")
	}
	original, err := term.MakeRaw(int(input.Fd()))
	if err != nil {
		return fmt.Errorf("enable attached terminal raw mode: %w", err)
	}
	defer func() {
		_, _ = io.WriteString(terminal.stdout, resetTerminalModes)
		_ = term.Restore(int(input.Fd()), original)
	}()
	_, _ = io.WriteString(terminal.stdout, "\x1b[<u\x1b[>4;0m")

	snapshot, err := terminal.attach()
	if err != nil {
		return err
	}
	if _, err := terminal.stdout.Write(snapshot.ANSI); err != nil {
		return fmt.Errorf("render attached snapshot: %w", err)
	}
	identity := snapshot.ProcessID
	filter := NewDetachKeyFilter(DefaultDetachWindow)
	resizeSignals := make(chan os.Signal, 1)
	signal.Notify(resizeSignals, syscall.SIGWINCH)
	defer signal.Stop(resizeSignals)

	for {
		now := terminal.now()
		if filter.Pending() && !now.Before(filter.Deadline()) {
			detached, err := terminal.route(identity, filter.Flush(now))
			if err != nil || detached {
				return err
			}
		}
		select {
		case <-terminal.supervisor.Done():
			return clientapi.ErrDisconnected
		case event, open := <-terminal.supervisor.Events():
			if !open {
				return clientapi.ErrDisconnected
			}
			done, err := terminal.renderEvent(identity, event)
			if err != nil || done {
				return err
			}
		case <-resizeSignals:
			if err := terminal.resize(identity); err != nil {
				return err
			}
		default:
		}

		poll := []unix.PollFd{{Fd: int32(input.Fd()), Events: unix.POLLIN}}
		count, err := unix.Poll(poll, int(attachedPollInterval/time.Millisecond))
		if err != nil && !errors.Is(err, syscall.EINTR) {
			return fmt.Errorf("poll attached terminal input: %w", err)
		}
		if count == 0 || poll[0].Revents&unix.POLLIN == 0 {
			continue
		}
		buffer := make([]byte, 4096)
		read, err := input.Read(buffer)
		if read > 0 {
			for _, value := range buffer[:read] {
				detached, routeErr := terminal.route(identity, filter.Push(terminal.now(), value))
				if routeErr != nil || detached {
					return routeErr
				}
			}
		}
		if err != nil {
			return fmt.Errorf("read attached terminal input: %w", err)
		}
	}
}

func (terminal *AttachedTerminal) attach() (clientapi.AttachmentSnapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if terminal.selected.Writer.State == session.WriterManaged && terminal.selected.ManagedID != nil {
		return terminal.supervisor.Attach(ctx, *terminal.selected.ManagedID, terminal.initial)
	}
	return terminal.supervisor.StartAndAttach(ctx, terminal.selected.ID, terminal.selected.CWD, terminal.initial)
}

func (terminal *AttachedTerminal) route(identity protocol.ProcessID, actions []InputAction) (bool, error) {
	data := make([]byte, 0, len(actions))
	for _, action := range actions {
		if action.Kind == DetachSession {
			ctx, cancel := context.WithTimeout(context.Background(), attachedRequestTimeout)
			err := terminal.supervisor.Detach(ctx, identity)
			cancel()
			return err == nil, err
		}
		data = append(data, action.Byte)
	}
	if len(data) == 0 {
		return false, nil
	}
	return false, terminal.supervisor.Input(identity, data)
}

func (terminal *AttachedTerminal) renderEvent(identity protocol.ProcessID, event clientapi.Event) (bool, error) {
	if event.Err != nil && !errors.Is(event.Err, protocol.ErrSequenceGap) {
		return false, event.Err
	}
	switch event.Kind {
	case clientapi.EventTerminalDelta:
		if event.Delta.ProcessID == identity {
			_, err := terminal.stdout.Write(event.Delta.Data)
			return false, err
		}
	case clientapi.EventScreenSnapshot:
		if event.Snapshot.ProcessID == identity {
			_, err := terminal.stdout.Write(event.Snapshot.ANSI)
			return false, err
		}
	case clientapi.EventControl:
		if event.Control.Type == protocol.MessageProcessExited && event.Control.ProcessID != nil && *event.Control.ProcessID == identity {
			return true, nil
		}
	}
	return false, nil
}

func (terminal *AttachedTerminal) resize(identity protocol.ProcessID) error {
	output, ok := terminal.stdout.(*os.File)
	if !ok || !term.IsTerminal(int(output.Fd())) {
		return nil
	}
	columns, rows, err := term.GetSize(int(output.Fd()))
	if err != nil {
		return fmt.Errorf("read attached terminal size: %w", err)
	}
	if columns <= 0 || rows <= 0 || columns > int(^uint16(0)) || rows > int(^uint16(0)) {
		return errors.New("attached terminal reported an invalid size")
	}
	ctx, cancel := context.WithTimeout(context.Background(), attachedRequestTimeout)
	defer cancel()
	return terminal.supervisor.Resize(ctx, identity, protocol.TerminalSize{Rows: uint16(rows), Columns: uint16(columns)})
}

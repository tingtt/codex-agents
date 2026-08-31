package pty

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"

	creackpty "github.com/creack/pty"
)

const attachmentBuffer = 256

var (
	// ErrAlreadyAttached indicates that another client owns the terminal stream.
	ErrAlreadyAttached = errors.New("PTY session already has an attached client")
	// ErrNotAttachOwner indicates that a detached or superseded client sent input.
	ErrNotAttachOwner = errors.New("client does not own the PTY attachment")
	// ErrSessionExited indicates that the child has exited and cannot be attached.
	ErrSessionExited = errors.New("PTY session child has exited")
)

// Size is a terminal size in rows and columns.
type Size struct {
	Rows    uint16
	Columns uint16
}

func (s Size) validate() error {
	if s.Rows == 0 || s.Columns == 0 {
		return fmt.Errorf("terminal size must be non-zero: %dx%d", s.Columns, s.Rows)
	}
	return nil
}

// Delta contains ordered terminal output newer than an attachment snapshot.
// A receiver that observes a sequence gap must request a new snapshot.
type Delta struct {
	Sequence uint64
	Data     []byte
}

// Session owns a child process PTY and drains output independently of clients.
type Session struct {
	mu       sync.Mutex
	master   *os.File
	command  *exec.Cmd
	terminal *terminal
	sequence uint64
	attached *Attachment
	waitErr  error
	eofSeen  bool
	eof      chan struct{}
	done     chan struct{}
}

// Start starts command in a new PTY with the requested initial size.
func Start(command *exec.Cmd, size Size) (*Session, error) {
	if command == nil {
		return nil, errors.New("command is required")
	}
	if err := size.validate(); err != nil {
		return nil, err
	}

	master, err := creackpty.StartWithSize(command, &creackpty.Winsize{
		Rows: size.Rows,
		Cols: size.Columns,
	})
	if err != nil {
		return nil, fmt.Errorf("start command in PTY: %w", err)
	}

	session := &Session{
		master:   master,
		command:  command,
		terminal: newTerminal(size),
		eof:      make(chan struct{}),
		done:     make(chan struct{}),
	}
	go session.drain()
	return session, nil
}

// EOF is closed when the PTY slave has closed and all available output has
// been drained. The child exit result may arrive later through Wait.
func (s *Session) EOF() <-chan struct{} {
	return s.eof
}

// Signal sends a signal to the still-associated child process.
func (s *Session) Signal(signal os.Signal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.done:
		return ErrSessionExited
	default:
	}
	if err := s.command.Process.Signal(signal); err != nil {
		return fmt.Errorf("signal PTY child: %w", err)
	}
	return nil
}

// PID returns the child process ID.
func (s *Session) PID() int {
	return s.command.Process.Pid
}

// Snapshot returns the current screen without changing attachment ownership.
func (s *Session) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.terminal.snapshot(s.sequence)
}

// Attach atomically returns the current screen and subscribes to newer output.
func (s *Session) Attach() (*Attachment, Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.done:
		return nil, Snapshot{}, ErrSessionExited
	default:
	}
	if s.eofSeen {
		return nil, Snapshot{}, ErrSessionExited
	}
	if s.attached != nil {
		return nil, Snapshot{}, ErrAlreadyAttached
	}

	attachment := &Attachment{
		session: s,
		updates: make(chan Delta, attachmentBuffer),
	}
	s.attached = attachment
	return attachment, s.terminal.snapshot(s.sequence), nil
}

// Wait waits for the child to exit and all PTY output to be drained.
func (s *Session) Wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.waitErr
	}
}

func (s *Session) drain() {
	buffer := make([]byte, 32*1024)
	for {
		count, readErr := s.master.Read(buffer)
		if count > 0 {
			s.recordOutput(buffer[:count])
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				// PTY masters commonly report EIO after the slave closes. The
				// child wait result remains the authoritative lifecycle result.
			}
			break
		}
	}
	s.mu.Lock()
	s.eofSeen = true
	close(s.eof)
	s.mu.Unlock()

	waitErr := s.command.Wait()
	_ = s.master.Close()

	s.mu.Lock()
	s.waitErr = waitErr
	if s.attached != nil {
		close(s.attached.updates)
		s.attached = nil
	}
	close(s.done)
	s.mu.Unlock()
}

func (s *Session) recordOutput(data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.terminal.feed(data); err != nil {
		return
	}
	s.sequence++
	if s.attached == nil {
		return
	}

	delta := Delta{
		Sequence: s.sequence,
		Data:     append([]byte(nil), data...),
	}
	select {
	case s.attached.updates <- delta:
	default:
		// Output drain must never depend on a slow client. A sequence gap
		// tells the client to obtain a fresh bounded screen snapshot.
	}
}

// Attachment is the sole input and resize owner for a Session.
type Attachment struct {
	session *Session
	updates chan Delta
}

// Updates returns ordered output following the snapshot returned by Attach.
func (a *Attachment) Updates() <-chan Delta {
	return a.updates
}

// Write sends input only while this attachment owns the session.
func (a *Attachment) Write(data []byte) (int, error) {
	a.session.mu.Lock()
	defer a.session.mu.Unlock()
	if a.session.attached != a {
		return 0, ErrNotAttachOwner
	}
	return a.session.master.Write(data)
}

// Resize changes the PTY and virtual screen only for the current owner.
func (a *Attachment) Resize(size Size) error {
	if err := size.validate(); err != nil {
		return err
	}

	a.session.mu.Lock()
	defer a.session.mu.Unlock()
	if a.session.attached != a {
		return ErrNotAttachOwner
	}
	if err := creackpty.Setsize(a.session.master, &creackpty.Winsize{
		Rows: size.Rows,
		Cols: size.Columns,
	}); err != nil {
		return fmt.Errorf("resize PTY: %w", err)
	}
	a.session.terminal.resize(size)
	return nil
}

// Detach releases input and update ownership without stopping the child.
func (a *Attachment) Detach() error {
	a.session.mu.Lock()
	defer a.session.mu.Unlock()
	if a.session.attached != a {
		return ErrNotAttachOwner
	}
	close(a.updates)
	a.session.attached = nil
	return nil
}

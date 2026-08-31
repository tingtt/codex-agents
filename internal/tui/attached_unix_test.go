//go:build darwin || linux

package tui

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	creackpty "github.com/creack/pty"
	clientapi "github.com/tingtt/codex-agents/internal/client"
	"github.com/tingtt/codex-agents/internal/protocol"
	"github.com/tingtt/codex-agents/internal/session"
)

type fakeSupervisor struct {
	mu         sync.Mutex
	snapshot   clientapi.AttachmentSnapshot
	events     chan clientapi.Event
	done       chan struct{}
	started    chan struct{}
	startOnce  sync.Once
	detaches   int
	inputs     []byte
	attachUsed bool
}

func newFakeSupervisor(t *testing.T) *fakeSupervisor {
	t.Helper()
	identity, err := protocol.NewProcessID()
	if err != nil {
		t.Fatal(err)
	}
	return &fakeSupervisor{
		snapshot: clientapi.AttachmentSnapshot{ProcessID: identity, ANSI: []byte("snapshot"), Size: protocol.TerminalSize{Rows: 24, Columns: 80}},
		events:   make(chan clientapi.Event, 16), done: make(chan struct{}), started: make(chan struct{}),
	}
}

func (fake *fakeSupervisor) List(context.Context, string, bool) (protocol.CatalogSnapshotBody, error) {
	return protocol.CatalogSnapshotBody{}, nil
}

func (*fakeSupervisor) Rename(context.Context, string, string) error { return nil }

func (fake *fakeSupervisor) StartAndAttach(context.Context, string, string, protocol.TerminalSize) (clientapi.AttachmentSnapshot, error) {
	fake.startOnce.Do(func() { close(fake.started) })
	return fake.snapshot, nil
}

func (fake *fakeSupervisor) Attach(context.Context, protocol.ProcessID, protocol.TerminalSize) (clientapi.AttachmentSnapshot, error) {
	fake.mu.Lock()
	fake.attachUsed = true
	fake.mu.Unlock()
	fake.startOnce.Do(func() { close(fake.started) })
	return fake.snapshot, nil
}

func (*fakeSupervisor) Resize(context.Context, protocol.ProcessID, protocol.TerminalSize) error {
	return nil
}

func (fake *fakeSupervisor) Detach(context.Context, protocol.ProcessID) error {
	fake.mu.Lock()
	fake.detaches++
	fake.mu.Unlock()
	return nil
}

func (*fakeSupervisor) CloseWriter(context.Context, protocol.WriterImpactToken, bool) error {
	return nil
}

func (fake *fakeSupervisor) Input(_ protocol.ProcessID, data []byte) error {
	fake.mu.Lock()
	fake.inputs = append(fake.inputs, data...)
	fake.mu.Unlock()
	return nil
}

func (fake *fakeSupervisor) Events() <-chan clientapi.Event { return fake.events }
func (fake *fakeSupervisor) Done() <-chan struct{}          { return fake.done }

func TestAttachedTerminalSingleControlBracketDetachesWithoutForwarding(t *testing.T) {
	fake := newFakeSupervisor(t)
	terminal, master := startAttachedTerminal(t, fake, session.Session{
		ID: "123e4567-e89b-12d3-a456-426614174000", CWD: t.TempDir(),
		Writer: session.WriterEvidence{State: session.WriterNone},
	})
	if _, err := master.Write([]byte{DetachKey}); err != nil {
		t.Fatal(err)
	}
	waitAttachedResult(t, terminal)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.detaches != 1 || len(fake.inputs) != 0 {
		t.Fatalf("detach calls=%d input=%v, want one detach and no forwarded byte", fake.detaches, fake.inputs)
	}
}

func TestAttachedTerminalDoubleControlBracketForwardsLiteralAndProcessExitReturns(t *testing.T) {
	fake := newFakeSupervisor(t)
	result, master := startAttachedTerminal(t, fake, session.Session{
		ID: "123e4567-e89b-12d3-a456-426614174000", CWD: t.TempDir(),
		Writer: session.WriterEvidence{State: session.WriterNone},
	})
	if _, err := master.Write([]byte{DetachKey, DetachKey}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		fake.mu.Lock()
		forwarded := bytes.Equal(fake.inputs, []byte{DetachKey})
		fake.mu.Unlock()
		if forwarded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("literal detach byte was not forwarded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	identity := fake.snapshot.ProcessID
	fake.events <- clientapi.Event{Kind: clientapi.EventControl, Control: protocol.ControlMessage{
		Type: protocol.MessageProcessExited, ProcessID: &identity,
	}}
	waitAttachedResult(t, result)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.detaches != 0 {
		t.Fatalf("double press detached %d times", fake.detaches)
	}
}

func TestAttachedTerminalUsesManagedAttach(t *testing.T) {
	fake := newFakeSupervisor(t)
	managedID := fake.snapshot.ProcessID
	terminal := NewAttachedTerminal(fake, session.Session{
		ID: "123e4567-e89b-12d3-a456-426614174000", Writer: session.WriterEvidence{State: session.WriterManaged}, ManagedID: &managedID,
	}, protocol.TerminalSize{Rows: 24, Columns: 80})
	if _, err := terminal.attach(); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !fake.attachUsed {
		t.Fatal("managed row started a new process instead of attaching")
	}
}

func startAttachedTerminal(t *testing.T, fake *fakeSupervisor, selected session.Session) (<-chan error, interface{ Write([]byte) (int, error) }) {
	t.Helper()
	master, slave, err := creackpty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = master.Close()
		_ = slave.Close()
	})
	var output bytes.Buffer
	terminal := NewAttachedTerminal(fake, selected, protocol.TerminalSize{Rows: 24, Columns: 80})
	terminal.SetStdin(slave)
	terminal.SetStdout(&output)
	terminal.SetStderr(&output)
	result := make(chan error, 1)
	go func() { result <- terminal.Run() }()
	select {
	case <-fake.started:
	case err := <-result:
		t.Fatalf("attached terminal ended before input: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("attached terminal did not start")
	}
	return result, master
}

func waitAttachedResult(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("attached terminal did not return")
	}
}

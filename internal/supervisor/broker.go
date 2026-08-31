package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sync"
	"syscall"
	"time"

	processinfo "github.com/tingtt/codex-agents/internal/process"
	"github.com/tingtt/codex-agents/internal/protocol"
	"github.com/tingtt/codex-agents/internal/pty"
)

var (
	// ErrManagedProcessNotFound indicates an unknown or already-exited identity.
	ErrManagedProcessNotFound = errors.New("managed process not found")
	// ErrAttachOwnerMismatch indicates that another client owns the PTY.
	ErrAttachOwnerMismatch = errors.New("managed process attachment owner mismatch")
	// ErrActiveManagedProcesses prevents graceful daemon shutdown from orphaning children.
	ErrActiveManagedProcesses = errors.New("active managed processes prevent daemon shutdown")
)

// RuntimeEventKind identifies lifecycle facts emitted by the broker.
type RuntimeEventKind string

const (
	EventProcessStarted     RuntimeEventKind = "processStarted"
	EventAttachmentChanged  RuntimeEventKind = "attachmentChanged"
	EventWriterLocksChanged RuntimeEventKind = "writerLocksChanged"
	EventPTYEOF             RuntimeEventKind = "ptyEOF"
	EventProcessExited      RuntimeEventKind = "processExited"
)

// RuntimeEvent contains lifecycle metadata but never terminal or conversation content.
type RuntimeEvent struct {
	Kind      RuntimeEventKind
	ProcessID protocol.ProcessID
	PID       int
	ExitCode  int
	ExitError string
}

// Frame converts a broker lifecycle event into its supervisor protocol event.
func (event RuntimeEvent) Frame() (protocol.Frame, error) {
	body, err := json.Marshal(struct {
		Event     RuntimeEventKind `json:"event"`
		PID       int              `json:"pid"`
		ExitCode  int              `json:"exitCode,omitempty"`
		ExitError string           `json:"exitError,omitempty"`
	}{
		Event:     event.Kind,
		PID:       event.PID,
		ExitCode:  event.ExitCode,
		ExitError: event.ExitError,
	})
	if err != nil {
		return protocol.Frame{}, fmt.Errorf("encode runtime event body: %w", err)
	}
	messageType := protocol.MessageRuntimeChanged
	if event.Kind == EventProcessExited {
		messageType = protocol.MessageProcessExited
	}
	return protocol.EncodeControl(protocol.ControlMessage{
		Type:      messageType,
		ProcessID: &event.ProcessID,
		Body:      body,
	})
}

type observedProcess func(int) (processinfo.Identity, error)

type managedSession struct {
	session    *pty.Session
	attachment *ManagedAttachment
	guard      processinfo.ChildGuard
}

// Broker owns live PTYs and keeps their persisted registry metadata coherent.
type Broker struct {
	mu       sync.Mutex
	registry *Registry
	store    *StateStore
	observe  observedProcess
	watchdog processinfo.WatchdogCommand
	sessions map[protocol.ProcessID]*managedSession
	events   chan RuntimeEvent
}

// SetWatchdogCommand configures the dedicated Darwin helper command. Linux
// ignores it because Pdeathsig is configured before child launch.
func (broker *Broker) SetWatchdogCommand(command processinfo.WatchdogCommand) {
	broker.mu.Lock()
	defer broker.mu.Unlock()
	broker.watchdog = command
}

// NewBroker creates an empty PTY broker. store may be nil for ephemeral tests.
func NewBroker(registry *Registry, store *StateStore) *Broker {
	if registry == nil {
		registry = NewRegistry()
	}
	return &Broker{
		registry: registry,
		store:    store,
		observe:  processinfo.Observe,
		sessions: make(map[protocol.ProcessID]*managedSession),
		events:   make(chan RuntimeEvent, 256),
	}
}

// Events returns broker lifecycle notifications.
func (broker *Broker) Events() <-chan RuntimeEvent {
	return broker.events
}

// Start reserves the thread, starts one PTY child, records its immutable
// process identity, and optionally attaches the initiating client.
func (broker *Broker) Start(threadID string, command *exec.Cmd, size pty.Size, attachOwner string) (ProcessRecord, *ManagedAttachment, pty.Snapshot, error) {
	if command == nil {
		return ProcessRecord{}, nil, pty.Snapshot{}, errors.New("managed process command is required")
	}
	reservation, err := broker.registry.ReserveStart(threadID)
	if err != nil {
		return ProcessRecord{}, nil, pty.Snapshot{}, err
	}
	defer reservation.Release()

	processinfo.ConfigureChild(command)
	session, err := pty.Start(command, size)
	if err != nil {
		return ProcessRecord{}, nil, pty.Snapshot{}, err
	}
	cleanup := func() {
		_ = session.Signal(os.Kill)
		_ = session.Wait(context.Background())
	}

	identity, err := broker.observe(session.PID())
	if err != nil {
		cleanup()
		return ProcessRecord{}, nil, pty.Snapshot{}, fmt.Errorf("observe started process: %w", err)
	}
	broker.mu.Lock()
	watchdogCommand := broker.watchdog
	broker.mu.Unlock()
	guard, err := processinfo.GuardChild(identity, watchdogCommand)
	if err != nil {
		cleanup()
		return ProcessRecord{}, nil, pty.Snapshot{}, fmt.Errorf("guard started process: %w", err)
	}
	cleanupGuard := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = guard.Disarm(ctx)
	}
	managedID, err := protocol.NewProcessID()
	if err != nil {
		cleanupGuard()
		cleanup()
		return ProcessRecord{}, nil, pty.Snapshot{}, err
	}
	ptyID, err := protocol.NewProcessID()
	if err != nil {
		cleanupGuard()
		cleanup()
		return ProcessRecord{}, nil, pty.Snapshot{}, err
	}

	var (
		attachment *ManagedAttachment
		snapshot   pty.Snapshot
	)
	state := ProcessDetached
	managed := &managedSession{session: session, guard: guard}
	if attachOwner != "" {
		ptyAttachment, attachedSnapshot, err := session.Attach()
		if err != nil {
			cleanupGuard()
			cleanup()
			return ProcessRecord{}, nil, pty.Snapshot{}, err
		}
		attachment = &ManagedAttachment{broker: broker, processID: managedID, owner: attachOwner, attachment: ptyAttachment}
		managed.attachment = attachment
		snapshot = attachedSnapshot
		state = ProcessAttached
	}

	record := ProcessRecord{
		ID:          managedID,
		ThreadID:    reservation.threadID,
		PID:         identity.PID,
		StartTime:   identity.StartTime,
		UID:         identity.UID,
		PTYIdentity: ptyID.String(),
		AttachOwner: attachOwner,
		State:       state,
	}
	if err := reservation.Commit(record); err != nil {
		if attachment != nil {
			_ = attachment.attachment.Detach()
		}
		cleanupGuard()
		cleanup()
		return ProcessRecord{}, nil, pty.Snapshot{}, err
	}

	broker.mu.Lock()
	broker.sessions[managedID] = managed
	if err := broker.persistLocked(); err != nil {
		delete(broker.sessions, managedID)
		broker.registry.Remove(managedID)
		broker.mu.Unlock()
		if attachment != nil {
			_ = attachment.attachment.Detach()
		}
		cleanupGuard()
		cleanup()
		return ProcessRecord{}, nil, pty.Snapshot{}, err
	}
	broker.mu.Unlock()

	broker.emit(RuntimeEvent{Kind: EventProcessStarted, ProcessID: managedID, PID: identity.PID})
	go broker.monitor(managedID, session)
	return cloneProcessRecord(record), attachment, snapshot, nil
}

// Attach assigns the sole PTY attachment to owner and returns an authoritative snapshot.
func (broker *Broker) Attach(identity protocol.ProcessID, owner string) (*ManagedAttachment, pty.Snapshot, error) {
	if owner == "" {
		return nil, pty.Snapshot{}, errors.New("attachment owner is required")
	}
	broker.mu.Lock()
	defer broker.mu.Unlock()
	managed, exists := broker.sessions[identity]
	if !exists {
		return nil, pty.Snapshot{}, ErrManagedProcessNotFound
	}
	if managed.attachment != nil {
		return nil, pty.Snapshot{}, pty.ErrAlreadyAttached
	}
	ptyAttachment, snapshot, err := managed.session.Attach()
	if err != nil {
		return nil, pty.Snapshot{}, err
	}
	attachment := &ManagedAttachment{broker: broker, processID: identity, owner: owner, attachment: ptyAttachment}
	managed.attachment = attachment
	record, _ := broker.registry.Get(identity)
	record.AttachOwner = owner
	record.State = ProcessAttached
	if err := broker.registry.Update(record); err != nil {
		managed.attachment = nil
		_ = ptyAttachment.Detach()
		return nil, pty.Snapshot{}, err
	}
	if err := broker.persistLocked(); err != nil {
		managed.attachment = nil
		_ = ptyAttachment.Detach()
		record.AttachOwner = ""
		record.State = ProcessDetached
		_ = broker.registry.Update(record)
		return nil, pty.Snapshot{}, err
	}
	broker.emit(RuntimeEvent{Kind: EventAttachmentChanged, ProcessID: identity, PID: record.PID})
	return attachment, snapshot, nil
}

// ShutdownAllowed refuses graceful daemon shutdown while a PTY child is active.
func (broker *Broker) ShutdownAllowed() error {
	broker.mu.Lock()
	defer broker.mu.Unlock()
	if len(broker.sessions) != 0 {
		return ErrActiveManagedProcesses
	}
	return nil
}

// HasActiveProcesses reports whether the daemon must remain alive for a child.
func (broker *Broker) HasActiveProcesses() bool {
	return broker.ShutdownAllowed() != nil
}

// Snapshot returns the bounded current screen for a live managed process.
func (broker *Broker) Snapshot(identity protocol.ProcessID) (pty.Snapshot, error) {
	broker.mu.Lock()
	defer broker.mu.Unlock()
	managed, exists := broker.sessions[identity]
	if !exists {
		return pty.Snapshot{}, ErrManagedProcessNotFound
	}
	return managed.session.Snapshot(), nil
}

// RecordForThread returns the managed process bound to a catalog thread.
func (broker *Broker) RecordForThread(threadID string) (ProcessRecord, bool) {
	for _, record := range broker.registry.List() {
		if record.ThreadID == threadID || slices.Contains(record.WriterLocks, threadID) {
			return record, true
		}
	}
	return ProcessRecord{}, false
}

// RecordForOwner returns the live managed process with an exact immutable OS
// identity match. PID alone is never sufficient.
func (broker *Broker) RecordForOwner(pid int, startTime uint64, uid uint32) (ProcessRecord, bool) {
	for _, record := range broker.registry.List() {
		if record.PID == pid && record.StartTime == startTime && record.UID == uid {
			return record, true
		}
	}
	return ProcessRecord{}, false
}

// UpdateWriterLocks records a managed process's complete observed lock set.
func (broker *Broker) UpdateWriterLocks(identity protocol.ProcessID, writerLocks []string) error {
	canonical := make([]string, 0, len(writerLocks))
	for _, threadID := range writerLocks {
		parsed, err := protocol.ParseProcessID(threadID)
		if err != nil {
			return fmt.Errorf("invalid writer lock thread ID: %w", err)
		}
		canonical = append(canonical, parsed.String())
	}
	broker.mu.Lock()
	defer broker.mu.Unlock()
	record, exists := broker.registry.Get(identity)
	if !exists {
		return ErrManagedProcessNotFound
	}
	canonical = slices.Compact(slices.Sorted(slices.Values(canonical)))
	if slices.Equal(record.WriterLocks, canonical) {
		return nil
	}
	record.WriterLocks = canonical
	if err := broker.registry.Update(record); err != nil {
		return err
	}
	if err := broker.persistLocked(); err != nil {
		return err
	}
	broker.emit(RuntimeEvent{Kind: EventWriterLocksChanged, ProcessID: identity, PID: record.PID})
	return nil
}

// Signal sends a lifecycle signal to an exactly matched live managed child.
// The registry identity and the kernel identity are both checked immediately
// before the PTY-owned process is signaled.
func (broker *Broker) Signal(identity protocol.ProcessID, expected processinfo.Identity, signal syscall.Signal) error {
	if signal != syscall.SIGTERM && signal != syscall.SIGKILL {
		return errors.New("unsupported managed process signal")
	}
	broker.mu.Lock()
	managed, exists := broker.sessions[identity]
	record, recorded := broker.registry.Get(identity)
	broker.mu.Unlock()
	if !exists || !recorded {
		return ErrManagedProcessNotFound
	}
	if (processinfo.Identity{PID: record.PID, StartTime: record.StartTime, UID: record.UID}) != expected {
		return processinfo.ErrProcessIdentityMismatch
	}
	if err := processinfo.Matches(expected); err != nil {
		return err
	}
	return managed.session.Signal(signal)
}

// ManagedAttachment is a client-scoped handle to one PTY attachment.
type ManagedAttachment struct {
	broker     *Broker
	processID  protocol.ProcessID
	owner      string
	attachment *pty.Attachment
}

// Updates returns ordered terminal deltas following the attachment snapshot.
func (attachment *ManagedAttachment) Updates() <-chan pty.Delta {
	return attachment.attachment.Updates()
}

// Write forwards input only while this owner remains attached.
func (attachment *ManagedAttachment) Write(data []byte) (int, error) {
	if err := attachment.ownsAttachment(); err != nil {
		return 0, err
	}
	return attachment.attachment.Write(data)
}

// Resize forwards a terminal resize only while this owner remains attached.
func (attachment *ManagedAttachment) Resize(size pty.Size) error {
	if err := attachment.ownsAttachment(); err != nil {
		return err
	}
	return attachment.attachment.Resize(size)
}

// Detach releases ownership while keeping the process and PTY alive.
func (attachment *ManagedAttachment) Detach() error {
	broker := attachment.broker
	broker.mu.Lock()
	defer broker.mu.Unlock()
	managed, exists := broker.sessions[attachment.processID]
	if !exists || managed.attachment != attachment {
		return ErrAttachOwnerMismatch
	}
	if err := attachment.attachment.Detach(); err != nil {
		return err
	}
	managed.attachment = nil
	record, _ := broker.registry.Get(attachment.processID)
	record.AttachOwner = ""
	record.State = ProcessDetached
	if err := broker.registry.Update(record); err != nil {
		return err
	}
	if err := broker.persistLocked(); err != nil {
		return err
	}
	broker.emit(RuntimeEvent{Kind: EventAttachmentChanged, ProcessID: attachment.processID, PID: record.PID})
	return nil
}

func (attachment *ManagedAttachment) ownsAttachment() error {
	broker := attachment.broker
	broker.mu.Lock()
	defer broker.mu.Unlock()
	managed, exists := broker.sessions[attachment.processID]
	if !exists || managed.attachment != attachment || attachment.owner == "" {
		return ErrAttachOwnerMismatch
	}
	return nil
}

func (broker *Broker) monitor(identity protocol.ProcessID, session *pty.Session) {
	<-session.EOF()
	broker.emit(RuntimeEvent{Kind: EventPTYEOF, ProcessID: identity, PID: session.PID()})
	waitErr := session.Wait(context.Background())

	broker.mu.Lock()
	managed := broker.sessions[identity]
	delete(broker.sessions, identity)
	broker.registry.Remove(identity)
	_ = broker.persistLocked()
	broker.mu.Unlock()
	if managed != nil && managed.guard != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = managed.guard.Disarm(ctx)
		cancel()
	}

	event := RuntimeEvent{Kind: EventProcessExited, ProcessID: identity, PID: session.PID()}
	if waitErr != nil {
		event.ExitError = waitErr.Error()
		var exitError *exec.ExitError
		if errors.As(waitErr, &exitError) {
			event.ExitCode = exitError.ExitCode()
		}
	}
	broker.emit(event)
}

func (broker *Broker) persistLocked() error {
	if broker.store == nil {
		return nil
	}
	return broker.store.Save(broker.registry.List())
}

func (broker *Broker) emit(event RuntimeEvent) {
	select {
	case broker.events <- event:
	default:
		// The registry is authoritative; a reconnect obtains a fresh snapshot.
	}
}

package supervisor

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/tingtt/codex-agents/internal/protocol"
)

var (
	// ErrStartReserved indicates another caller is starting the same thread.
	ErrStartReserved = errors.New("managed process start is already reserved")
	// ErrThreadManaged indicates that a process already owns the thread binding.
	ErrThreadManaged = errors.New("thread already has a managed process")
	// ErrInvalidReservation indicates an expired or foreign start reservation.
	ErrInvalidReservation = errors.New("invalid managed process start reservation")
)

// ProcessState is the supervisor-owned lifecycle state.
type ProcessState string

const (
	ProcessStarting ProcessState = "starting"
	ProcessAttached ProcessState = "attached"
	ProcessDetached ProcessState = "detached"
	ProcessStopping ProcessState = "stopping"
)

// ProcessRecord is the persistable process identity and binding metadata. It
// intentionally contains no terminal output or Codex conversation content.
type ProcessRecord struct {
	ID          protocol.ProcessID `json:"id"`
	ThreadID    string             `json:"threadId"`
	PID         int                `json:"pid"`
	StartTime   uint64             `json:"startTime"`
	UID         uint32             `json:"uid"`
	PTYIdentity string             `json:"ptyIdentity"`
	AttachOwner string             `json:"attachOwner,omitempty"`
	WriterLocks []string           `json:"writerLocks,omitempty"`
	State       ProcessState       `json:"state"`
}

// Registry atomically owns start reservations and managed process metadata.
type Registry struct {
	mu           sync.RWMutex
	records      map[protocol.ProcessID]ProcessRecord
	byThread     map[string]protocol.ProcessID
	reservations map[string]protocol.ProcessID
}

// NewRegistry creates an empty managed process registry.
func NewRegistry() *Registry {
	return &Registry{
		records:      make(map[protocol.ProcessID]ProcessRecord),
		byThread:     make(map[string]protocol.ProcessID),
		reservations: make(map[string]protocol.ProcessID),
	}
}

// StartReservation is the exclusive right to start one thread. Call Commit or
// Release on every successful reservation.
type StartReservation struct {
	registry *Registry
	threadID string
	token    protocol.ProcessID
}

// ReserveStart atomically reserves a canonical thread UUID.
func (registry *Registry) ReserveStart(threadID string) (*StartReservation, error) {
	identity, err := protocol.ParseProcessID(threadID)
	if err != nil {
		return nil, fmt.Errorf("invalid thread ID: %w", err)
	}
	canonical := identity.String()
	token, err := protocol.NewProcessID()
	if err != nil {
		return nil, err
	}

	registry.mu.Lock()
	defer registry.mu.Unlock()
	if _, exists := registry.byThread[canonical]; exists {
		return nil, ErrThreadManaged
	}
	if _, exists := registry.reservations[canonical]; exists {
		return nil, ErrStartReserved
	}
	registry.reservations[canonical] = token
	return &StartReservation{registry: registry, threadID: canonical, token: token}, nil
}

// Commit converts this reservation into a managed record.
func (reservation *StartReservation) Commit(record ProcessRecord) error {
	if reservation == nil || reservation.registry == nil {
		return ErrInvalidReservation
	}
	if err := validateProcessRecord(record); err != nil {
		return err
	}
	if record.ThreadID != reservation.threadID {
		return fmt.Errorf("%w: record thread %q does not match %q", ErrInvalidReservation, record.ThreadID, reservation.threadID)
	}

	registry := reservation.registry
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if token, exists := registry.reservations[reservation.threadID]; !exists || token != reservation.token {
		return ErrInvalidReservation
	}
	if _, exists := registry.records[record.ID]; exists {
		return fmt.Errorf("managed process identity already exists: %s", record.ID)
	}
	if _, exists := registry.byThread[record.ThreadID]; exists {
		return ErrThreadManaged
	}
	delete(registry.reservations, reservation.threadID)
	registry.records[record.ID] = cloneProcessRecord(record)
	registry.byThread[record.ThreadID] = record.ID
	reservation.registry = nil
	return nil
}

// Release abandons an uncommitted reservation. It is idempotent.
func (reservation *StartReservation) Release() {
	if reservation == nil || reservation.registry == nil {
		return
	}
	registry := reservation.registry
	registry.mu.Lock()
	if registry.reservations[reservation.threadID] == reservation.token {
		delete(registry.reservations, reservation.threadID)
	}
	registry.mu.Unlock()
	reservation.registry = nil
}

// Get returns an immutable copy of one record.
func (registry *Registry) Get(identity protocol.ProcessID) (ProcessRecord, bool) {
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	record, ok := registry.records[identity]
	return cloneProcessRecord(record), ok
}

// List returns an immutable snapshot of all managed records.
func (registry *Registry) List() []ProcessRecord {
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	records := make([]ProcessRecord, 0, len(registry.records))
	for _, record := range registry.records {
		records = append(records, cloneProcessRecord(record))
	}
	slices.SortFunc(records, func(left, right ProcessRecord) int {
		return strings.Compare(left.ID.String(), right.ID.String())
	})
	return records
}

// Update atomically replaces mutable metadata while preserving identity.
func (registry *Registry) Update(record ProcessRecord) error {
	if err := validateProcessRecord(record); err != nil {
		return err
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	previous, exists := registry.records[record.ID]
	if !exists {
		return fmt.Errorf("managed process not found: %s", record.ID)
	}
	if previous.ThreadID != record.ThreadID || previous.PID != record.PID || previous.StartTime != record.StartTime || previous.UID != record.UID || previous.PTYIdentity != record.PTYIdentity {
		return errors.New("managed process immutable identity changed")
	}
	registry.records[record.ID] = cloneProcessRecord(record)
	return nil
}

// Remove forgets a process after its exit has been observed.
func (registry *Registry) Remove(identity protocol.ProcessID) (ProcessRecord, bool) {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	record, exists := registry.records[identity]
	if !exists {
		return ProcessRecord{}, false
	}
	delete(registry.records, identity)
	delete(registry.byThread, record.ThreadID)
	return cloneProcessRecord(record), true
}

func validateProcessRecord(record ProcessRecord) error {
	if record.ID.IsZero() {
		return protocol.ErrInvalidProcessID
	}
	threadID, err := protocol.ParseProcessID(record.ThreadID)
	if err != nil || threadID.String() != record.ThreadID {
		return fmt.Errorf("invalid canonical thread ID: %q", record.ThreadID)
	}
	if record.PID <= 0 || record.StartTime == 0 || record.PTYIdentity == "" {
		return errors.New("managed process requires PID, start time, and PTY identity")
	}
	switch record.State {
	case ProcessStarting, ProcessAttached, ProcessDetached, ProcessStopping:
	default:
		return fmt.Errorf("invalid managed process state: %q", record.State)
	}
	return nil
}

func cloneProcessRecord(record ProcessRecord) ProcessRecord {
	record.WriterLocks = slices.Clone(record.WriterLocks)
	return record
}

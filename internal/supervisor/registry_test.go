package supervisor

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tingtt/codex-agents/internal/protocol"
)

const registryThreadID = "223e4567-e89b-12d3-a456-426614174000"

func TestRegistryAllowsOneConcurrentStartReservation(t *testing.T) {
	registry := NewRegistry()
	const callers = 20
	var (
		started atomic.Int32
		wg      sync.WaitGroup
		winner  *StartReservation
		mu      sync.Mutex
	)
	gate := make(chan struct{})
	wg.Add(callers)
	for range callers {
		go func() {
			defer wg.Done()
			<-gate
			reservation, err := registry.ReserveStart(registryThreadID)
			if err != nil {
				if !errors.Is(err, ErrStartReserved) {
					t.Errorf("ReserveStart() error = %v", err)
				}
				return
			}
			started.Add(1)
			mu.Lock()
			winner = reservation
			mu.Unlock()
		}()
	}
	close(gate)
	wg.Wait()
	if got := started.Load(); got != 1 {
		t.Fatalf("successful start reservations = %d, want 1", got)
	}
	winner.Release()
}

func TestReservationCommitAndRemoveLifecycle(t *testing.T) {
	registry := NewRegistry()
	reservation, err := registry.ReserveStart(registryThreadID)
	if err != nil {
		t.Fatal(err)
	}
	record := validProcessRecord(t)
	if err := reservation.Commit(record); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.ReserveStart(registryThreadID); !errors.Is(err, ErrThreadManaged) {
		t.Fatalf("duplicate managed start error = %v, want ErrThreadManaged", err)
	}

	got, exists := registry.Get(record.ID)
	if !exists || got.PID != record.PID {
		t.Fatalf("Get() = (%+v, %v), want committed record", got, exists)
	}
	got.WriterLocks[0] = "mutated"
	unchanged, _ := registry.Get(record.ID)
	if unchanged.WriterLocks[0] != record.WriterLocks[0] {
		t.Fatal("registry returned mutable writer lock storage")
	}

	removed, exists := registry.Remove(record.ID)
	if !exists || removed.ID != record.ID {
		t.Fatalf("Remove() = (%+v, %v), want committed record", removed, exists)
	}
	if replacement, err := registry.ReserveStart(registryThreadID); err != nil {
		t.Fatalf("reserve after removal: %v", err)
	} else {
		replacement.Release()
	}
}

func TestReservationRejectsMismatchedRecordWithoutConsumingReservation(t *testing.T) {
	registry := NewRegistry()
	reservation, err := registry.ReserveStart(registryThreadID)
	if err != nil {
		t.Fatal(err)
	}
	record := validProcessRecord(t)
	record.ThreadID = "323e4567-e89b-12d3-a456-426614174000"
	if err := reservation.Commit(record); !errors.Is(err, ErrInvalidReservation) {
		t.Fatalf("Commit() error = %v, want ErrInvalidReservation", err)
	}
	reservation.Release()
	if next, err := registry.ReserveStart(registryThreadID); err != nil {
		t.Fatalf("reservation remained stuck: %v", err)
	} else {
		next.Release()
	}
}

func TestRuntimeEventFrameUsesLifecycleMessageContract(t *testing.T) {
	record := validProcessRecord(t)
	for _, test := range []struct {
		kind RuntimeEventKind
		want protocol.MessageType
	}{
		{kind: EventProcessStarted, want: protocol.MessageRuntimeChanged},
		{kind: EventAttachmentChanged, want: protocol.MessageRuntimeChanged},
		{kind: EventWriterLocksChanged, want: protocol.MessageRuntimeChanged},
		{kind: EventPTYEOF, want: protocol.MessageRuntimeChanged},
		{kind: EventProcessExited, want: protocol.MessageProcessExited},
	} {
		frame, err := (RuntimeEvent{Kind: test.kind, ProcessID: record.ID, PID: record.PID}).Frame()
		if err != nil {
			t.Fatalf("Frame(%s): %v", test.kind, err)
		}
		message, err := protocol.DecodeControl(frame)
		if err != nil {
			t.Fatalf("DecodeControl(%s): %v", test.kind, err)
		}
		if message.Type != test.want || message.ProcessID == nil || *message.ProcessID != record.ID {
			t.Errorf("event %s decoded as %+v, want %s for %s", test.kind, message, test.want, record.ID)
		}
	}
}

func validProcessRecord(t *testing.T) ProcessRecord {
	t.Helper()
	identity, err := protocol.NewProcessID()
	if err != nil {
		t.Fatal(err)
	}
	return ProcessRecord{
		ID:          identity,
		ThreadID:    registryThreadID,
		PID:         123,
		StartTime:   456,
		UID:         789,
		PTYIdentity: "pty-fixture",
		WriterLocks: []string{"lock-a"},
		State:       ProcessDetached,
	}
}

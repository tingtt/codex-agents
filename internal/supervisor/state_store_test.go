package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	processinfo "github.com/tingtt/codex-agents/internal/process"
)

func TestStateStoreAtomicRoundTripFiltersStaleRecords(t *testing.T) {
	runtimeDirectory := filepath.Join(t.TempDir(), "runtime")
	store, err := NewStateStore(runtimeDirectory, uint32(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	valid := validProcessRecord(t)
	pidReused := validProcessRecord(t)
	pidReused.PID = 456
	pidReused.StartTime = 999
	pidReused.ThreadID = "423e4567-e89b-12d3-a456-426614174000"
	missingPTY := validProcessRecord(t)
	missingPTY.PID = 789
	missingPTY.ThreadID = "523e4567-e89b-12d3-a456-426614174000"
	if err := store.Save([]ProcessRecord{valid, pidReused, missingPTY}); err != nil {
		t.Fatal(err)
	}

	statePath := filepath.Join(runtimeDirectory, StateFilename)
	info, err := os.Lstat(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("state mode = %04o, want 0600", got)
	}
	entries, err := os.ReadDir(runtimeDirectory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".runtime-state-") {
			t.Fatalf("temporary state file remains after commit: %s", entry.Name())
		}
	}

	validator := RecordValidatorFunc(func(_ context.Context, record ProcessRecord) error {
		switch record.PID {
		case pidReused.PID:
			return errors.New("process start time mismatch")
		case missingPTY.PID:
			return errors.New("PTY is not recoverable")
		default:
			return nil
		}
	})
	restored, rejected, err := store.LoadValidated(context.Background(), validator)
	if err != nil {
		t.Fatal(err)
	}
	if len(restored) != 1 || restored[0].ID != valid.ID {
		t.Fatalf("restored records = %+v, want only %s", restored, valid.ID)
	}
	if len(rejected) != 2 {
		t.Fatalf("rejected records = %d, want 2", len(rejected))
	}
}

func TestStateStoreDoesNotPersistTerminalContent(t *testing.T) {
	runtimeDirectory := filepath.Join(t.TempDir(), "runtime")
	store, err := NewStateStore(runtimeDirectory, uint32(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	record := validProcessRecord(t)
	if err := store.Save([]ProcessRecord{record}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(runtimeDirectory, StateFilename))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"prompt", "response", "terminalOutput", "approval"} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("runtime state contains forbidden content field %q", forbidden)
		}
	}
}

func TestStateStoreRejectsInsecureStateFile(t *testing.T) {
	runtimeDirectory := filepath.Join(t.TempDir(), "runtime")
	store, err := NewStateStore(runtimeDirectory, uint32(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(runtimeDirectory, StateFilename)
	if err := os.WriteFile(statePath, []byte(`{"version":1,"records":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err = store.LoadValidated(context.Background(), RecordValidatorFunc(func(context.Context, ProcessRecord) error { return nil }))
	if err == nil {
		t.Fatal("LoadValidated() accepted an insecure state file")
	}
}

func TestLiveRecordValidatorChecksStartTimeAndPTY(t *testing.T) {
	identity, err := processinfo.Observe(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	record := validProcessRecord(t)
	record.PID = identity.PID
	record.StartTime = identity.StartTime
	record.UID = identity.UID
	validator := LiveRecordValidator{PTYAvailable: func(value string) bool {
		return value == record.PTYIdentity
	}}
	if err := validator.Validate(context.Background(), record); err != nil {
		t.Fatal(err)
	}

	reused := record
	reused.StartTime++
	if err := validator.Validate(context.Background(), reused); !errors.Is(err, processinfo.ErrProcessIdentityMismatch) {
		t.Fatalf("PID reuse validation error = %v, want ErrProcessIdentityMismatch", err)
	}
	if err := (LiveRecordValidator{}).Validate(context.Background(), record); err == nil {
		t.Fatal("validator restored a record without an attachable PTY")
	}
}

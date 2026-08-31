package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	processinfo "github.com/tingtt/codex-agents/internal/process"
	"github.com/tingtt/codex-agents/internal/protocol"
)

const (
	stateVersion     = 1
	maxStateFileSize = 1 << 20
	// StateFilename is the private persisted runtime registry filename.
	StateFilename = "runtime-state.json"
)

// RecordValidator proves that a persisted PID/start-time/PTY tuple is still
// the same attachable managed process.
type RecordValidator interface {
	Validate(context.Context, ProcessRecord) error
}

// RecordValidatorFunc adapts a function to RecordValidator.
type RecordValidatorFunc func(context.Context, ProcessRecord) error

// Validate implements RecordValidator.
func (validator RecordValidatorFunc) Validate(ctx context.Context, record ProcessRecord) error {
	return validator(ctx, record)
}

// RejectedRecord preserves why stale state was not restored as Managed.
type RejectedRecord struct {
	Record ProcessRecord
	Err    error
}

// LiveRecordValidator rejects PID reuse and any PTY that the current daemon
// cannot prove is still attachable. A restarted v1 daemon normally supplies a
// PTYAvailable function that returns false for every stale entry.
type LiveRecordValidator struct {
	PTYAvailable func(string) bool
}

// Validate implements RecordValidator.
func (validator LiveRecordValidator) Validate(_ context.Context, record ProcessRecord) error {
	identity := processinfo.Identity{PID: record.PID, StartTime: record.StartTime, UID: record.UID}
	if err := processinfo.Matches(identity); err != nil {
		return err
	}
	if validator.PTYAvailable == nil || !validator.PTYAvailable(record.PTYIdentity) {
		return errors.New("persisted PTY is not attachable")
	}
	return nil
}

type stateDocument struct {
	Version int             `json:"version"`
	Records []ProcessRecord `json:"records"`
}

// StateStore atomically persists only process identity and binding metadata.
type StateStore struct {
	runtimeDirectory string
	uid              uint32
}

// NewStateStore validates the private runtime directory used by the state file.
func NewStateStore(runtimeDirectory string, uid uint32) (*StateStore, error) {
	if err := PrepareRuntimeDirectory(runtimeDirectory, uid); err != nil {
		return nil, err
	}
	return &StateStore{runtimeDirectory: runtimeDirectory, uid: uid}, nil
}

// Save atomically replaces the state document with mode 0600.
func (store *StateStore) Save(records []ProcessRecord) error {
	for _, record := range records {
		if err := validateProcessRecord(record); err != nil {
			return fmt.Errorf("validate persisted process %s: %w", record.ID, err)
		}
	}
	document := stateDocument{Version: stateVersion, Records: records}
	data, err := json.Marshal(document)
	if err != nil {
		return fmt.Errorf("encode runtime state: %w", err)
	}
	data = append(data, '\n')

	temporary, err := os.CreateTemp(store.runtimeDirectory, ".runtime-state-*")
	if err != nil {
		return fmt.Errorf("create temporary runtime state: %w", err)
	}
	temporaryPath := temporary.Name()
	committed := false
	defer func() {
		_ = temporary.Close()
		if !committed {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return fmt.Errorf("secure temporary runtime state: %w", err)
	}
	if _, err := temporary.Write(data); err != nil {
		return fmt.Errorf("write temporary runtime state: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("sync temporary runtime state: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close temporary runtime state: %w", err)
	}
	statePath := filepath.Join(store.runtimeDirectory, StateFilename)
	if err := os.Rename(temporaryPath, statePath); err != nil {
		return fmt.Errorf("commit runtime state: %w", err)
	}
	committed = true

	directory, err := os.Open(store.runtimeDirectory)
	if err != nil {
		return fmt.Errorf("open runtime directory for sync: %w", err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync runtime directory: %w", err)
	}
	return nil
}

// LoadValidated returns only records whose live process identity and PTY are
// both proven by validator. Rejected records remain non-managed evidence.
func (store *StateStore) LoadValidated(ctx context.Context, validator RecordValidator) ([]ProcessRecord, []RejectedRecord, error) {
	if validator == nil {
		return nil, nil, errors.New("runtime state validator is required")
	}
	statePath := filepath.Join(store.runtimeDirectory, StateFilename)
	info, err := os.Lstat(statePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("inspect runtime state: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return nil, nil, fmt.Errorf("runtime state must be a regular 0600 file")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != store.uid {
		return nil, nil, fmt.Errorf("runtime state has an untrusted owner")
	}
	if info.Size() > maxStateFileSize {
		return nil, nil, fmt.Errorf("runtime state exceeds %d bytes", maxStateFileSize)
	}

	file, err := os.Open(statePath)
	if err != nil {
		return nil, nil, fmt.Errorf("open runtime state: %w", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxStateFileSize+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read runtime state: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var document stateDocument
	if err := decoder.Decode(&document); err != nil {
		return nil, nil, fmt.Errorf("decode runtime state: %w", err)
	}
	if document.Version != stateVersion {
		return nil, nil, fmt.Errorf("unsupported runtime state version: %d", document.Version)
	}
	if err := requireJSONEOF(decoder); err != nil {
		return nil, nil, err
	}

	valid := make([]ProcessRecord, 0, len(document.Records))
	rejected := make([]RejectedRecord, 0)
	seenProcesses := make(map[protocol.ProcessID]struct{}, len(document.Records))
	seenThreads := make(map[string]struct{}, len(document.Records))
	for _, record := range document.Records {
		if err := validateProcessRecord(record); err != nil {
			rejected = append(rejected, RejectedRecord{Record: record, Err: err})
			continue
		}
		if _, exists := seenProcesses[record.ID]; exists {
			rejected = append(rejected, RejectedRecord{Record: record, Err: errors.New("duplicate process identity")})
			continue
		}
		if _, exists := seenThreads[record.ThreadID]; exists {
			rejected = append(rejected, RejectedRecord{Record: record, Err: errors.New("duplicate thread binding")})
			continue
		}
		if err := validator.Validate(ctx, record); err != nil {
			rejected = append(rejected, RejectedRecord{Record: record, Err: err})
			continue
		}
		seenProcesses[record.ID] = struct{}{}
		seenThreads[record.ThreadID] = struct{}{}
		valid = append(valid, cloneProcessRecord(record))
	}
	return valid, rejected, nil
}

func requireJSONEOF(decoder *json.Decoder) error {
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("runtime state contains trailing JSON")
		}
		return fmt.Errorf("decode trailing runtime state: %w", err)
	}
	return nil
}

package session

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/tingtt/codex-agents/internal/appserver"
	"github.com/tingtt/codex-agents/internal/protocol"
)

type AgentState string

const (
	AgentWorking    AgentState = "working"
	AgentNeedsInput AgentState = "needsInput"
	AgentIdle       AgentState = "idle"
	AgentError      AgentState = "error"
	AgentUnknown    AgentState = "unknown"
)

type WriterState string

const (
	WriterNone    WriterState = "none"
	WriterManaged WriterState = "managed"
	WriterCLI     WriterState = "cli"
	WriterShared  WriterState = "shared"
	WriterUnknown WriterState = "unknown"
)

type EvidenceLevel string

const (
	EvidenceAuthoritative EvidenceLevel = "authoritative"
	EvidenceDerived       EvidenceLevel = "derived"
	EvidenceUnknown       EvidenceLevel = "unknown"
)

type AgentEvidence struct {
	State  AgentState
	Level  EvidenceLevel
	Source string
}

type WriterEvidence struct {
	State  WriterState
	Source string
}

// WriterOwnerEvidence is a read-only process snapshot associated with every
// lock held by one observed writer. It does not imply close permission.
type WriterOwnerEvidence struct {
	Category   string
	PID        int
	StartTime  uint64
	UID        uint32
	Executable string
	Command    []string
	ThreadIDs  []string
}

type WriterObservation struct {
	Writer WriterEvidence
	Owner  *WriterOwnerEvidence
}

const (
	WriterCategoryDirectCLI  = "directCLI"
	WriterCategoryManagedCLI = "managedCLI"
)

// Session is the domain catalog model. Agent and writer state remain separate.
type Session struct {
	ID              string
	Name            string
	Preview         string
	CWD             string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	AppServerStatus string
	ActiveFlags     []string
	LatestTurn      *TurnEvidence
	Agent           AgentEvidence
	Writer          WriterEvidence
	WriterOwner     *WriterOwnerEvidence
	ManagedID       *protocol.ProcessID
	Attached        bool
}

type TurnEvidence struct {
	ID          string
	Status      string
	StartedAt   *time.Time
	CompletedAt *time.Time
}

// FromAppServer converts stable protocol metadata and rejects unsafe identity/path values.
func FromAppServer(thread appserver.Thread) (Session, error) {
	identity, err := protocol.ParseProcessID(thread.ID)
	if err != nil {
		return Session{}, fmt.Errorf("invalid catalog thread ID: %w", err)
	}
	if !filepath.IsAbs(thread.CWD) {
		return Session{}, fmt.Errorf("thread %s cwd is not absolute: %q", identity, thread.CWD)
	}
	converted := Session{
		ID:              identity.String(),
		CWD:             filepath.Clean(thread.CWD),
		CreatedAt:       time.Unix(thread.CreatedAt, 0),
		UpdatedAt:       time.Unix(thread.UpdatedAt, 0),
		AppServerStatus: thread.Status.Type,
		ActiveFlags:     append([]string(nil), thread.Status.ActiveFlags...),
		Agent:           AgentEvidence{State: AgentUnknown, Level: EvidenceUnknown, Source: "unreduced"},
		Writer:          WriterEvidence{State: WriterUnknown, Source: "runtime not observed"},
	}
	if thread.Name != nil {
		converted.Name = *thread.Name
	}
	if thread.Preview != nil {
		converted.Preview = *thread.Preview
	}
	return converted, nil
}

// DisplayName returns the best non-sensitive list label available.
func (session Session) DisplayName() string {
	if name := strings.TrimSpace(session.Name); name != "" {
		return name
	}
	if preview := strings.TrimSpace(session.Preview); preview != "" {
		return preview
	}
	return session.ID
}

func turnEvidence(turn *appserver.Turn) *TurnEvidence {
	if turn == nil {
		return nil
	}
	evidence := &TurnEvidence{ID: turn.ID, Status: turn.Status}
	if turn.StartedAt != nil {
		value := time.Unix(*turn.StartedAt, 0)
		evidence.StartedAt = &value
	}
	if turn.CompletedAt != nil {
		value := time.Unix(*turn.CompletedAt, 0)
		evidence.CompletedAt = &value
	}
	return evidence
}

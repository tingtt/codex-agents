package protocol

import (
	"encoding/json"
	"fmt"
)

type TerminalSize struct {
	Rows    uint16 `json:"rows"`
	Columns uint16 `json:"columns"`
}

func (size TerminalSize) Validate() error {
	if size.Rows == 0 || size.Columns == 0 {
		return fmt.Errorf("terminal size must be non-zero: %dx%d", size.Columns, size.Rows)
	}
	return nil
}

type ListSubscribeBody struct {
	CurrentCWD string `json:"currentCwd"`
	AllFolders bool   `json:"allFolders"`
}

type RenameBody struct {
	ThreadID string `json:"threadId"`
	Name     string `json:"name"`
}

type StartAndAttachBody struct {
	ThreadID string       `json:"threadId"`
	CWD      string       `json:"cwd"`
	Size     TerminalSize `json:"size"`
}

type AttachBody struct {
	Size TerminalSize `json:"size"`
}

type ResizeBody struct {
	Size TerminalSize `json:"size"`
}

// WriterImpactToken is the complete process evidence a user approved. The
// supervisor must re-observe every field before it sends a signal.
type WriterImpactToken struct {
	Category   string     `json:"category"`
	PID        int        `json:"pid"`
	StartTime  uint64     `json:"startTime"`
	UID        uint32     `json:"uid"`
	Executable string     `json:"executable"`
	Command    []string   `json:"command"`
	ThreadIDs  []string   `json:"threadIds"`
	ManagedID  *ProcessID `json:"managedId,omitempty"`
}

type CloseWriterBody struct {
	Impact WriterImpactToken `json:"impact"`
	Force  bool              `json:"force,omitempty"`
}

type WriterClosedBody struct {
	Force bool `json:"force,omitempty"`
}

// CatalogSession is the stable supervisor-to-client overview projection.
type CatalogSession struct {
	ID            string              `json:"id"`
	Name          string              `json:"name,omitempty"`
	Preview       string              `json:"preview,omitempty"`
	CWD           string              `json:"cwd"`
	UpdatedAt     int64               `json:"updatedAt"`
	AgentState    string              `json:"agentState"`
	EvidenceLevel string              `json:"evidenceLevel"`
	WriterState   string              `json:"writerState"`
	WriterReason  string              `json:"writerReason,omitempty"`
	WriterOwner   *CatalogWriterOwner `json:"writerOwner,omitempty"`
	ManagedID     *ProcessID          `json:"managedId,omitempty"`
	Attached      bool                `json:"attached,omitempty"`
}

type CatalogWriterOwner struct {
	Category   string   `json:"category"`
	PID        int      `json:"pid"`
	StartTime  uint64   `json:"startTime"`
	UID        uint32   `json:"uid"`
	Executable string   `json:"executable"`
	Command    []string `json:"command"`
	ThreadIDs  []string `json:"threadIds"`
}

type CatalogSnapshotBody struct {
	Sessions []CatalogSession `json:"sessions"`
	Warnings []string         `json:"warnings,omitempty"`
}

type AttachedBody struct {
	ANSI []byte       `json:"ansi"`
	Size TerminalSize `json:"size"`
}

type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func MarshalBody(value any) (json.RawMessage, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode control body: %w", err)
	}
	return body, nil
}

func DecodeBody(message ControlMessage, target any) error {
	if len(message.Body) == 0 {
		return fmt.Errorf("%w: %s requires a body", ErrInvalidControlMessage, message.Type)
	}
	if err := json.Unmarshal(message.Body, target); err != nil {
		return fmt.Errorf("decode %s body: %w", message.Type, err)
	}
	return nil
}

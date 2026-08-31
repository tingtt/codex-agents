package protocol

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const (
	processIDSize            = 16
	terminalOutputPrefixSize = processIDSize + 8
)

var (
	// ErrInvalidProcessID indicates a missing or malformed managed identity.
	ErrInvalidProcessID = errors.New("invalid managed process identity")
	// ErrInvalidTerminalFrame indicates a kind or payload layout mismatch.
	ErrInvalidTerminalFrame = errors.New("invalid terminal frame")
	// ErrSequenceGap indicates that a terminal delta is not the next update.
	ErrSequenceGap = errors.New("terminal output sequence gap")
)

// ProcessID is an opaque managed process identity that remains stable across
// attach and detach. It is independent of an operating-system PID.
type ProcessID [processIDSize]byte

// NewProcessID returns a cryptographically random opaque process identity.
func NewProcessID() (ProcessID, error) {
	var identity ProcessID
	if _, err := rand.Read(identity[:]); err != nil {
		return ProcessID{}, fmt.Errorf("generate managed process identity: %w", err)
	}
	// Use UUID variant/version bits solely to preserve the canonical shape.
	identity[6] = identity[6]&0x0f | 0x40
	identity[8] = identity[8]&0x3f | 0x80
	return identity, nil
}

// ParseProcessID parses a canonical UUID-shaped process identity.
func ParseProcessID(value string) (ProcessID, error) {
	compact := strings.ReplaceAll(value, "-", "")
	if len(compact) != processIDSize*2 {
		return ProcessID{}, fmt.Errorf("%w: %q", ErrInvalidProcessID, value)
	}
	decoded, err := hex.DecodeString(compact)
	if err != nil {
		return ProcessID{}, fmt.Errorf("%w: %q", ErrInvalidProcessID, value)
	}
	var identity ProcessID
	copy(identity[:], decoded)
	if identity.IsZero() {
		return ProcessID{}, fmt.Errorf("%w: zero identity", ErrInvalidProcessID)
	}
	return identity, nil
}

// IsZero reports whether the identity is absent.
func (identity ProcessID) IsZero() bool {
	return identity == ProcessID{}
}

// String returns the canonical UUID-shaped representation.
func (identity ProcessID) String() string {
	encoded := hex.EncodeToString(identity[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:]
}

// TerminalInputFrame scopes raw input bytes to one managed process.
func TerminalInputFrame(identity ProcessID, data []byte) (Frame, error) {
	if identity.IsZero() {
		return Frame{}, ErrInvalidProcessID
	}
	if len(data) > MaxPayloadSize-processIDSize {
		return Frame{}, fmt.Errorf("%w: terminal input", ErrFrameTooLarge)
	}
	payload := make([]byte, processIDSize+len(data))
	copy(payload, identity[:])
	copy(payload[processIDSize:], data)
	return Frame{Kind: FrameTerminalInput, Payload: payload}, nil
}

// ParseTerminalInput validates and separates a raw terminal input frame.
func ParseTerminalInput(frame Frame) (ProcessID, []byte, error) {
	if frame.Kind != FrameTerminalInput || len(frame.Payload) < processIDSize {
		return ProcessID{}, nil, ErrInvalidTerminalFrame
	}
	var identity ProcessID
	copy(identity[:], frame.Payload[:processIDSize])
	if identity.IsZero() {
		return ProcessID{}, nil, ErrInvalidProcessID
	}
	return identity, append([]byte(nil), frame.Payload[processIDSize:]...), nil
}

// TerminalOutputFrame scopes raw output bytes and a sequence to one process.
func TerminalOutputFrame(identity ProcessID, sequence uint64, data []byte) (Frame, error) {
	if identity.IsZero() {
		return Frame{}, ErrInvalidProcessID
	}
	if len(data) > MaxPayloadSize-terminalOutputPrefixSize {
		return Frame{}, fmt.Errorf("%w: terminal output", ErrFrameTooLarge)
	}
	payload := make([]byte, terminalOutputPrefixSize+len(data))
	copy(payload, identity[:])
	binary.BigEndian.PutUint64(payload[processIDSize:terminalOutputPrefixSize], sequence)
	copy(payload[terminalOutputPrefixSize:], data)
	return Frame{Kind: FrameTerminalOutput, Payload: payload}, nil
}

// ParseTerminalOutput validates and separates a raw terminal output frame.
func ParseTerminalOutput(frame Frame) (ProcessID, uint64, []byte, error) {
	if frame.Kind != FrameTerminalOutput || len(frame.Payload) < terminalOutputPrefixSize {
		return ProcessID{}, 0, nil, ErrInvalidTerminalFrame
	}
	var identity ProcessID
	copy(identity[:], frame.Payload[:processIDSize])
	if identity.IsZero() {
		return ProcessID{}, 0, nil, ErrInvalidProcessID
	}
	sequence := binary.BigEndian.Uint64(frame.Payload[processIDSize:terminalOutputPrefixSize])
	return identity, sequence, append([]byte(nil), frame.Payload[terminalOutputPrefixSize:]...), nil
}

// SequenceTracker validates deltas following an authoritative snapshot.
type SequenceTracker struct {
	next         uint64
	synchronized bool
}

// Reset records the sequence represented by a new authoritative snapshot.
func (tracker *SequenceTracker) Reset(snapshotSequence uint64) {
	tracker.next = snapshotSequence + 1
	tracker.synchronized = true
}

// Accept validates one delta and advances the expected sequence.
func (tracker *SequenceTracker) Accept(sequence uint64) error {
	if !tracker.synchronized || sequence != tracker.next {
		tracker.synchronized = false
		return &SequenceGapError{Expected: tracker.next, Got: sequence}
	}
	tracker.next++
	return nil
}

// NeedsResnapshot reports whether deltas must be ignored until an authoritative
// screen snapshot resets the sequence.
func (tracker *SequenceTracker) NeedsResnapshot() bool {
	return !tracker.synchronized
}

// SequenceGapError records the expected and observed delta sequence.
type SequenceGapError struct {
	Expected uint64
	Got      uint64
}

func (gap *SequenceGapError) Error() string {
	return fmt.Sprintf("%v: expected %d, got %d", ErrSequenceGap, gap.Expected, gap.Got)
}

// Unwrap supports errors.Is with ErrSequenceGap.
func (gap *SequenceGapError) Unwrap() error {
	return ErrSequenceGap
}

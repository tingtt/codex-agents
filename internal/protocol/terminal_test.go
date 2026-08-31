package protocol

import (
	"bytes"
	"errors"
	"testing"
)

const testProcessID = "123e4567-e89b-12d3-a456-426614174000"

func TestProcessIDRoundTrip(t *testing.T) {
	identity := mustProcessID(t)
	if got := identity.String(); got != testProcessID {
		t.Fatalf("identity string = %q, want %q", got, testProcessID)
	}
}

func TestNewProcessIDIsNonZeroAndCanonical(t *testing.T) {
	first, err := NewProcessID()
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewProcessID()
	if err != nil {
		t.Fatal(err)
	}
	if first.IsZero() || first == second {
		t.Fatalf("generated identities are not distinct non-zero values: %s, %s", first, second)
	}
	if parsed, err := ParseProcessID(first.String()); err != nil || parsed != first {
		t.Fatalf("generated identity does not round trip: parsed=%s error=%v", parsed, err)
	}
}

func TestParseProcessIDRejectsMalformedAndZeroValues(t *testing.T) {
	for _, value := range []string{
		"not-a-process-id",
		"00000000-0000-0000-0000-000000000000",
		"123e4567-e89b-12d3-a456-42661417400z",
	} {
		if _, err := ParseProcessID(value); !errors.Is(err, ErrInvalidProcessID) {
			t.Errorf("ParseProcessID(%q) error = %v, want %v", value, err, ErrInvalidProcessID)
		}
	}
}

func TestTerminalInputFramePreservesRawBytes(t *testing.T) {
	identity := mustProcessID(t)
	want := []byte{0x00, 0x1b, 0xff}
	frame, err := TerminalInputFrame(identity, want)
	if err != nil {
		t.Fatalf("create terminal input frame: %v", err)
	}
	gotIdentity, got, err := ParseTerminalInput(frame)
	if err != nil {
		t.Fatalf("parse terminal input frame: %v", err)
	}
	if gotIdentity != identity || !bytes.Equal(got, want) {
		t.Fatalf("parsed input = (%s, %v), want (%s, %v)", gotIdentity, got, identity, want)
	}
}

func TestTerminalOutputFramePreservesIdentitySequenceAndRawBytes(t *testing.T) {
	identity := mustProcessID(t)
	want := []byte{0x00, 0x1b, 0xff}
	frame, err := TerminalOutputFrame(identity, 42, want)
	if err != nil {
		t.Fatalf("create terminal output frame: %v", err)
	}
	gotIdentity, sequence, got, err := ParseTerminalOutput(frame)
	if err != nil {
		t.Fatalf("parse terminal output frame: %v", err)
	}
	if gotIdentity != identity || sequence != 42 || !bytes.Equal(got, want) {
		t.Fatalf("parsed output = (%s, %d, %v), want (%s, 42, %v)", gotIdentity, sequence, got, identity, want)
	}
}

func TestTerminalFramesRejectMissingIdentityAndTruncatedMetadata(t *testing.T) {
	if _, err := TerminalInputFrame(ProcessID{}, nil); !errors.Is(err, ErrInvalidProcessID) {
		t.Fatalf("zero input identity error = %v, want %v", err, ErrInvalidProcessID)
	}
	if _, err := TerminalOutputFrame(ProcessID{}, 1, nil); !errors.Is(err, ErrInvalidProcessID) {
		t.Fatalf("zero output identity error = %v, want %v", err, ErrInvalidProcessID)
	}
	if _, _, err := ParseTerminalInput(Frame{Kind: FrameTerminalInput, Payload: make([]byte, processIDSize-1)}); !errors.Is(err, ErrInvalidTerminalFrame) {
		t.Fatalf("truncated input error = %v, want %v", err, ErrInvalidTerminalFrame)
	}
	if _, _, _, err := ParseTerminalOutput(Frame{Kind: FrameTerminalOutput, Payload: make([]byte, terminalOutputPrefixSize-1)}); !errors.Is(err, ErrInvalidTerminalFrame) {
		t.Fatalf("truncated output error = %v, want %v", err, ErrInvalidTerminalFrame)
	}
}

func TestSequenceTrackerRequiresNextDeltaAndRecoversFromSnapshot(t *testing.T) {
	var tracker SequenceTracker
	tracker.Reset(10)
	if err := tracker.Accept(11); err != nil {
		t.Fatalf("accept next delta: %v", err)
	}
	if err := tracker.Accept(13); !errors.Is(err, ErrSequenceGap) {
		t.Fatalf("gap error = %v, want %v", err, ErrSequenceGap)
	}
	if !tracker.NeedsResnapshot() {
		t.Fatal("tracker did not request a replacement snapshot after a gap")
	}
	if err := tracker.Accept(12); !errors.Is(err, ErrSequenceGap) {
		t.Fatalf("desynchronized tracker error = %v, want %v", err, ErrSequenceGap)
	}

	tracker.Reset(20)
	if tracker.NeedsResnapshot() {
		t.Fatal("tracker remained desynchronized after a replacement snapshot")
	}
	if err := tracker.Accept(21); err != nil {
		t.Fatalf("accept delta after replacement snapshot: %v", err)
	}
}

func mustProcessID(t *testing.T) ProcessID {
	t.Helper()
	identity, err := ParseProcessID(testProcessID)
	if err != nil {
		t.Fatalf("parse test process identity: %v", err)
	}
	return identity
}

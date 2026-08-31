package protocol

import (
	"errors"
	"testing"
)

func TestControlHandshakeRoundTrip(t *testing.T) {
	want := ControlMessage{Type: MessageHello, ProtocolMajor: ProtocolMajor}
	frame, err := EncodeControl(want)
	if err != nil {
		t.Fatalf("encode handshake: %v", err)
	}
	got, err := DecodeControl(frame)
	if err != nil {
		t.Fatalf("decode handshake: %v", err)
	}
	if got.Type != want.Type || got.ProtocolMajor != want.ProtocolMajor {
		t.Fatalf("handshake = %#v, want %#v", got, want)
	}
}

func TestControlRejectsProtocolMajorMismatch(t *testing.T) {
	_, err := EncodeControl(ControlMessage{Type: MessageHello, ProtocolMajor: ProtocolMajor + 1})
	if !errors.Is(err, ErrProtocolMajorMismatch) {
		t.Fatalf("protocol mismatch error = %v, want %v", err, ErrProtocolMajorMismatch)
	}
}

func TestControlRequiresRequestAndProcessIdentity(t *testing.T) {
	identity := mustProcessID(t)
	for name, message := range map[string]ControlMessage{
		"missing request": {Type: MessageAttach, ProcessID: &identity},
		"missing process": {Type: MessageAttach, RequestID: "request-1"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := EncodeControl(message); !errors.Is(err, ErrInvalidControlMessage) {
				t.Fatalf("validation error = %v, want %v", err, ErrInvalidControlMessage)
			}
		})
	}
}

func TestScreenSnapshotRequiresSequence(t *testing.T) {
	identity := mustProcessID(t)
	message := ControlMessage{Type: MessageScreenSnapshot, ProcessID: &identity}
	if _, err := EncodeControl(message); !errors.Is(err, ErrInvalidControlMessage) {
		t.Fatalf("missing sequence error = %v, want %v", err, ErrInvalidControlMessage)
	}
}

func TestUnknownMessageMustBeMarkedOptional(t *testing.T) {
	mandatory := Frame{Kind: FrameControlJSON, Payload: []byte(`{"type":"future"}`)}
	if _, err := DecodeControl(mandatory); !errors.Is(err, ErrUnknownMandatoryMessage) {
		t.Fatalf("mandatory unknown error = %v, want %v", err, ErrUnknownMandatoryMessage)
	}

	optional := Frame{Kind: FrameControlJSON, Payload: []byte(`{"type":"future","optional":true}`)}
	message, err := DecodeControl(optional)
	if err != nil {
		t.Fatalf("decode optional message: %v", err)
	}
	if message.Type != "future" || !message.Optional {
		t.Fatalf("optional message = %#v", message)
	}
}

func TestControlRejectsTrailingJSONValue(t *testing.T) {
	frame := Frame{Kind: FrameControlJSON, Payload: []byte(`{"type":"hello","protocolMajor":1} {}`)}
	if _, err := DecodeControl(frame); !errors.Is(err, ErrInvalidControlMessage) {
		t.Fatalf("trailing JSON error = %v, want %v", err, ErrInvalidControlMessage)
	}
}

func TestControlProcessIDUsesCanonicalString(t *testing.T) {
	identity := mustProcessID(t)
	sequence := uint64(42)
	frame, err := EncodeControl(ControlMessage{
		Type:      MessageScreenSnapshot,
		ProcessID: &identity,
		Sequence:  &sequence,
	})
	if err != nil {
		t.Fatalf("encode snapshot: %v", err)
	}
	message, err := DecodeControl(frame)
	if err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if message.ProcessID == nil || *message.ProcessID != identity {
		t.Fatalf("decoded process identity = %v, want %s", message.ProcessID, identity)
	}
}

func TestAttachedResponseRequiresCorrelationIdentityAndSequence(t *testing.T) {
	identity := mustProcessID(t)
	sequence := uint64(7)
	body, err := MarshalBody(AttachedBody{ANSI: []byte("screen"), Size: TerminalSize{Rows: 24, Columns: 80}})
	if err != nil {
		t.Fatal(err)
	}
	message := ControlMessage{
		Type: MessageAttached, RequestID: "attach-1", ProcessID: &identity,
		Sequence: &sequence, Body: body,
	}
	frame, err := EncodeControl(message)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeControl(frame)
	if err != nil {
		t.Fatal(err)
	}
	var attached AttachedBody
	if err := DecodeBody(decoded, &attached); err != nil {
		t.Fatal(err)
	}
	if string(attached.ANSI) != "screen" || attached.Size.Columns != 80 {
		t.Fatalf("attached body = %+v", attached)
	}
}

func TestCatalogWriterOwnerRoundTrip(t *testing.T) {
	body, err := MarshalBody(CatalogSnapshotBody{Sessions: []CatalogSession{{
		ID: "123e4567-e89b-12d3-a456-426614174000", CWD: "/workspace",
		WriterState: "cli", WriterOwner: &CatalogWriterOwner{
			Category: "directCLI", PID: 42, StartTime: 99, UID: 501,
			Executable: "/usr/local/bin/codex", Command: []string{"codex", "resume"},
			ThreadIDs: []string{"123e4567-e89b-12d3-a456-426614174000"},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	var snapshot CatalogSnapshotBody
	if err := DecodeBody(ControlMessage{Type: MessageCatalogSnapshot, Body: body}, &snapshot); err != nil {
		t.Fatal(err)
	}
	owner := snapshot.Sessions[0].WriterOwner
	if owner == nil || owner.PID != 42 || owner.Category != "directCLI" || len(owner.ThreadIDs) != 1 {
		t.Fatalf("writer owner round trip = %+v", owner)
	}
}

func TestWriterImpactTokenRoundTrip(t *testing.T) {
	managedID := mustProcessID(t)
	want := CloseWriterBody{Impact: WriterImpactToken{
		Category: "managedCLI", PID: 42, StartTime: 99, UID: 501,
		Executable: "/usr/local/bin/codex", Command: []string{"codex", "resume"},
		ThreadIDs: []string{"123e4567-e89b-12d3-a456-426614174000"}, ManagedID: &managedID,
	}, Force: true}
	body, err := MarshalBody(want)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := EncodeControl(ControlMessage{Type: MessageCloseWriter, RequestID: "close-1", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	message, err := DecodeControl(frame)
	if err != nil {
		t.Fatal(err)
	}
	var got CloseWriterBody
	if err := DecodeBody(message, &got); err != nil {
		t.Fatal(err)
	}
	if got.Impact.ManagedID == nil || *got.Impact.ManagedID != managedID || got.Impact.PID != want.Impact.PID || !got.Force {
		t.Fatalf("close writer body = %+v", got)
	}
}

func FuzzDecodeControl(f *testing.F) {
	f.Add([]byte(`{"type":"hello","protocolMajor":1}`))
	f.Add([]byte(`{"type":"future","optional":true}`))
	f.Add([]byte(`not-json`))

	f.Fuzz(func(t *testing.T, payload []byte) {
		_, _ = DecodeControl(Frame{Kind: FrameControlJSON, Payload: payload})
	})
}

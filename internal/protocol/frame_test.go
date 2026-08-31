package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	want := []Frame{
		{Kind: FrameControlJSON, Payload: []byte(`{"type":"attach"}`)},
		{Kind: FrameTerminalInput, Payload: []byte{0x00, 0x1d, 0xff}},
		{Kind: FrameTerminalOutput, Payload: []byte("terminal output")},
	}
	var stream bytes.Buffer
	encoder := NewEncoder(&stream)
	for _, frame := range want {
		if err := encoder.WriteFrame(frame); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}

	decoder := NewDecoder(&stream)
	for index, expected := range want {
		got, err := decoder.ReadFrame()
		if err != nil {
			t.Fatalf("read frame %d: %v", index, err)
		}
		if got.Kind != expected.Kind || !bytes.Equal(got.Payload, expected.Payload) {
			t.Fatalf("frame %d = %#v, want %#v", index, got, expected)
		}
	}
	if _, err := decoder.ReadFrame(); !errors.Is(err, io.EOF) {
		t.Fatalf("read after final frame error = %v, want EOF", err)
	}
}

func TestDecoderReadsFragmentedFrame(t *testing.T) {
	encoded := encodeFrame(t, Frame{Kind: FrameTerminalOutput, Payload: []byte("fragmented")})
	decoder := NewDecoder(&chunkReader{reader: bytes.NewReader(encoded), maximum: 2})

	got, err := decoder.ReadFrame()
	if err != nil {
		t.Fatalf("read fragmented frame: %v", err)
	}
	if string(got.Payload) != "fragmented" {
		t.Fatalf("payload = %q, want fragmented", got.Payload)
	}
}

func TestDecoderRejectsOversizedFrameBeforePayload(t *testing.T) {
	header := frameHeader(MaxPayloadSize+1, FrameTerminalOutput)
	_, err := NewDecoder(bytes.NewReader(header)).ReadFrame()
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized frame error = %v, want %v", err, ErrFrameTooLarge)
	}
}

func TestDecoderRejectsUnknownMandatoryKind(t *testing.T) {
	_, err := NewDecoder(bytes.NewReader(frameHeader(0, 0x7f))).ReadFrame()
	if !errors.Is(err, ErrUnknownMandatoryKind) {
		t.Fatalf("unknown kind error = %v, want %v", err, ErrUnknownMandatoryKind)
	}
}

func TestDecoderSkipsUnknownOptionalFrame(t *testing.T) {
	unknown := append(frameHeader(3, 0x80), []byte("new")...)
	known := encodeFrame(t, Frame{Kind: FrameControlJSON, Payload: []byte(`{"type":"ready"}`)})
	decoder := NewDecoder(bytes.NewReader(append(unknown, known...)))

	got, err := decoder.ReadFrame()
	if err != nil {
		t.Fatalf("read frame after optional extension: %v", err)
	}
	if got.Kind != FrameControlJSON || string(got.Payload) != `{"type":"ready"}` {
		t.Fatalf("frame = %#v, want ready control frame", got)
	}
}

func TestDecoderRejectsTruncatedPayload(t *testing.T) {
	stream := append(frameHeader(4, FrameTerminalInput), []byte("two")...)
	_, err := NewDecoder(bytes.NewReader(stream)).ReadFrame()
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated frame error = %v, want unexpected EOF", err)
	}
}

func TestEncoderKeepsConcurrentFramesIntact(t *testing.T) {
	const writers = 20
	var stream bytes.Buffer
	encoder := NewEncoder(&stream)
	var group sync.WaitGroup
	for writer := 0; writer < writers; writer++ {
		group.Add(1)
		go func() {
			defer group.Done()
			payload := []byte(fmt.Sprintf("writer-%02d", writer))
			if err := encoder.WriteFrame(Frame{Kind: FrameTerminalOutput, Payload: payload}); err != nil {
				t.Errorf("write concurrent frame: %v", err)
			}
		}()
	}
	group.Wait()

	seen := make(map[string]bool, writers)
	decoder := NewDecoder(&stream)
	for range writers {
		frame, err := decoder.ReadFrame()
		if err != nil {
			t.Fatalf("read concurrent frame: %v", err)
		}
		seen[string(frame.Payload)] = true
	}
	if len(seen) != writers {
		t.Fatalf("decoded %d unique frames, want %d", len(seen), writers)
	}
}

func FuzzDecoder(f *testing.F) {
	f.Add(encodeFrame(f, Frame{Kind: FrameControlJSON, Payload: []byte(`{"type":"ready"}`)}))
	f.Add(frameHeader(MaxPayloadSize+1, FrameTerminalOutput))
	f.Add([]byte{0, 0, 0, 0, 0x7f})

	f.Fuzz(func(t *testing.T, input []byte) {
		frame, err := NewDecoder(bytes.NewReader(input)).ReadFrame()
		if err == nil && len(frame.Payload) > MaxPayloadSize {
			t.Fatalf("decoded payload has %d bytes, limit is %d", len(frame.Payload), MaxPayloadSize)
		}
	})
}

type testingTB interface {
	Helper()
	Fatalf(string, ...any)
}

func encodeFrame(t testingTB, frame Frame) []byte {
	t.Helper()
	var stream bytes.Buffer
	if err := NewEncoder(&stream).WriteFrame(frame); err != nil {
		t.Fatalf("encode frame: %v", err)
	}
	return stream.Bytes()
}

func frameHeader(payloadSize int, kind FrameKind) []byte {
	header := make([]byte, frameHeaderSize)
	binary.BigEndian.PutUint32(header[:4], uint32(payloadSize))
	header[4] = byte(kind)
	return header
}

type chunkReader struct {
	reader  io.Reader
	maximum int
}

func (reader *chunkReader) Read(destination []byte) (int, error) {
	if len(destination) > reader.maximum {
		destination = destination[:reader.maximum]
	}
	return reader.reader.Read(destination)
}

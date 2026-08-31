package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
)

const (
	// MaxPayloadSize bounds allocation before a frame payload is read.
	MaxPayloadSize  = 8 << 20
	frameHeaderSize = 5
	optionalKindBit = 0x80
)

var (
	// ErrFrameTooLarge indicates that a frame exceeds MaxPayloadSize.
	ErrFrameTooLarge = errors.New("protocol frame payload exceeds limit")
	// ErrUnknownMandatoryKind indicates an unsupported frame that cannot be ignored.
	ErrUnknownMandatoryKind = errors.New("unknown mandatory protocol frame kind")
)

// FrameKind identifies the interpretation and direction of a frame payload.
// Kinds with the high bit set are optional extensions and may be skipped by
// peers that do not recognize them.
type FrameKind byte

const (
	// FrameControlJSON contains a UTF-8 JSON control message.
	FrameControlJSON FrameKind = 0x01
	// FrameTerminalInput contains raw client-to-supervisor terminal bytes.
	FrameTerminalInput FrameKind = 0x02
	// FrameTerminalOutput contains raw supervisor-to-client terminal bytes.
	FrameTerminalOutput FrameKind = 0x03
)

// Frame is one complete protocol message. Payload length does not include Kind.
type Frame struct {
	Kind    FrameKind
	Payload []byte
}

func (kind FrameKind) known() bool {
	switch kind {
	case FrameControlJSON, FrameTerminalInput, FrameTerminalOutput:
		return true
	default:
		return false
	}
}

func (kind FrameKind) mandatory() bool {
	return byte(kind)&optionalKindBit == 0
}

// Encoder writes complete frames without allowing concurrent writes to
// interleave their headers and payloads.
type Encoder struct {
	writer io.Writer
	mu     sync.Mutex
}

// NewEncoder creates a frame encoder for writer.
func NewEncoder(writer io.Writer) *Encoder {
	return &Encoder{writer: writer}
}

// WriteFrame writes one big-endian length, kind byte, and payload.
func (encoder *Encoder) WriteFrame(frame Frame) error {
	if len(frame.Payload) > MaxPayloadSize {
		return fmt.Errorf("%w: got %d bytes, limit is %d", ErrFrameTooLarge, len(frame.Payload), MaxPayloadSize)
	}
	if !frame.Kind.known() && frame.Kind.mandatory() {
		return fmt.Errorf("%w: 0x%02x", ErrUnknownMandatoryKind, byte(frame.Kind))
	}

	header := [frameHeaderSize]byte{}
	binary.BigEndian.PutUint32(header[:4], uint32(len(frame.Payload)))
	header[4] = byte(frame.Kind)

	encoder.mu.Lock()
	defer encoder.mu.Unlock()
	if err := writeFull(encoder.writer, header[:]); err != nil {
		return fmt.Errorf("write frame header: %w", err)
	}
	if err := writeFull(encoder.writer, frame.Payload); err != nil {
		return fmt.Errorf("write frame payload: %w", err)
	}
	return nil
}

func writeFull(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		written, err := writer.Write(data)
		if written > 0 {
			data = data[written:]
		}
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

// Decoder reads complete frames and skips unknown optional extensions.
type Decoder struct {
	reader io.Reader
}

// NewDecoder creates a frame decoder for reader.
func NewDecoder(reader io.Reader) *Decoder {
	return &Decoder{reader: reader}
}

// ReadFrame reads the next known frame. Oversized payloads and unknown
// mandatory kinds are rejected before allocating a payload buffer.
func (decoder *Decoder) ReadFrame() (Frame, error) {
	for {
		header := [frameHeaderSize]byte{}
		if _, err := io.ReadFull(decoder.reader, header[:]); err != nil {
			return Frame{}, err
		}

		payloadSize := binary.BigEndian.Uint32(header[:4])
		if payloadSize > MaxPayloadSize {
			return Frame{}, fmt.Errorf("%w: got %d bytes, limit is %d", ErrFrameTooLarge, payloadSize, MaxPayloadSize)
		}
		kind := FrameKind(header[4])
		if !kind.known() {
			if kind.mandatory() {
				return Frame{}, fmt.Errorf("%w: 0x%02x", ErrUnknownMandatoryKind, byte(kind))
			}
			if _, err := io.CopyN(io.Discard, decoder.reader, int64(payloadSize)); err != nil {
				return Frame{}, fmt.Errorf("discard optional frame payload: %w", err)
			}
			continue
		}

		payload := make([]byte, int(payloadSize))
		if _, err := io.ReadFull(decoder.reader, payload); err != nil {
			return Frame{}, err
		}
		return Frame{Kind: kind, Payload: payload}, nil
	}
}

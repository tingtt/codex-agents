package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
)

// ProtocolMajor is the incompatible-change boundary for client handshakes.
const ProtocolMajor uint16 = 1

const maxRequestIDLength = 128

var (
	// ErrInvalidControlMessage indicates missing or inconsistent metadata.
	ErrInvalidControlMessage = errors.New("invalid control message")
	// ErrProtocolMajorMismatch indicates incompatible client and supervisor versions.
	ErrProtocolMajorMismatch = errors.New("protocol major version mismatch")
	// ErrUnknownMandatoryMessage indicates an unsupported required message type.
	ErrUnknownMandatoryMessage = errors.New("unknown mandatory control message")
)

// MessageType identifies a JSON control operation or event.
type MessageType string

const (
	MessageHello           MessageType = "hello"
	MessageReady           MessageType = "ready"
	MessageError           MessageType = "error"
	MessageListSubscribe   MessageType = "listSubscribe"
	MessageCatalogSnapshot MessageType = "catalogSnapshot"
	MessageRename          MessageType = "rename"
	MessageRenamed         MessageType = "renamed"
	MessageStartAndAttach  MessageType = "startAndAttach"
	MessageAttach          MessageType = "attach"
	MessageAttached        MessageType = "attached"
	MessageResize          MessageType = "resize"
	MessageResized         MessageType = "resized"
	MessageDetach          MessageType = "detach"
	MessageDetached        MessageType = "detached"
	MessageCloseWriter     MessageType = "closeWriter"
	MessageWriterClosed    MessageType = "writerClosed"
	MessageClose           MessageType = "close"
	MessageResnapshot      MessageType = "resnapshot"
	MessageScreenSnapshot  MessageType = "screenSnapshot"
	MessageRuntimeChanged  MessageType = "runtimeChanged"
	MessageProcessExited   MessageType = "processExited"
)

// Known reports whether this protocol version implements the message type.
func (messageType MessageType) Known() bool {
	switch messageType {
	case MessageHello,
		MessageReady,
		MessageError,
		MessageListSubscribe,
		MessageCatalogSnapshot,
		MessageRename,
		MessageRenamed,
		MessageStartAndAttach,
		MessageAttach,
		MessageAttached,
		MessageResize,
		MessageResized,
		MessageDetach,
		MessageDetached,
		MessageCloseWriter,
		MessageWriterClosed,
		MessageClose,
		MessageResnapshot,
		MessageScreenSnapshot,
		MessageRuntimeChanged,
		MessageProcessExited:
		return true
	default:
		return false
	}
}

// ControlMessage is the stable envelope for JSON control frames. Body remains
// message-specific so domain payloads do not leak into the frame codec.
type ControlMessage struct {
	Type          MessageType     `json:"type"`
	Optional      bool            `json:"optional,omitempty"`
	RequestID     string          `json:"requestId,omitempty"`
	ProtocolMajor uint16          `json:"protocolMajor,omitempty"`
	ProcessID     *ProcessID      `json:"processId,omitempty"`
	Sequence      *uint64         `json:"sequence,omitempty"`
	Body          json.RawMessage `json:"body,omitempty"`
}

// EncodeControl validates and encodes one JSON control frame.
func EncodeControl(message ControlMessage) (Frame, error) {
	if err := message.Validate(); err != nil {
		return Frame{}, err
	}
	payload, err := json.Marshal(message)
	if err != nil {
		return Frame{}, fmt.Errorf("encode control message: %w", err)
	}
	return Frame{Kind: FrameControlJSON, Payload: payload}, nil
}

// DecodeControl validates one JSON control frame and rejects trailing values.
func DecodeControl(frame Frame) (ControlMessage, error) {
	if frame.Kind != FrameControlJSON {
		return ControlMessage{}, fmt.Errorf("%w: frame kind 0x%02x", ErrInvalidControlMessage, byte(frame.Kind))
	}
	decoder := json.NewDecoder(bytes.NewReader(frame.Payload))
	var message ControlMessage
	if err := decoder.Decode(&message); err != nil {
		return ControlMessage{}, fmt.Errorf("decode control message: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return ControlMessage{}, fmt.Errorf("%w: trailing JSON value", ErrInvalidControlMessage)
		}
		return ControlMessage{}, fmt.Errorf("decode trailing control data: %w", err)
	}
	if err := message.Validate(); err != nil {
		return ControlMessage{}, err
	}
	return message, nil
}

// Validate enforces metadata required by each control message contract.
func (message ControlMessage) Validate() error {
	if message.Type == "" {
		return fmt.Errorf("%w: missing type", ErrInvalidControlMessage)
	}
	if !message.Type.Known() {
		if message.Optional {
			return nil
		}
		return fmt.Errorf("%w: %q", ErrUnknownMandatoryMessage, message.Type)
	}
	if message.Optional {
		return fmt.Errorf("%w: known message %q cannot be optional", ErrInvalidControlMessage, message.Type)
	}

	if message.Type == MessageHello || message.Type == MessageReady {
		if message.ProtocolMajor != ProtocolMajor {
			return fmt.Errorf("%w: got %d, want %d", ErrProtocolMajorMismatch, message.ProtocolMajor, ProtocolMajor)
		}
	} else if message.ProtocolMajor != 0 {
		return fmt.Errorf("%w: protocolMajor is handshake-only", ErrInvalidControlMessage)
	}

	if message.requiresRequestID() {
		if err := validateRequestID(message.RequestID); err != nil {
			return err
		}
	} else if message.RequestID != "" {
		if message.Type != MessageError && message.Type != MessageScreenSnapshot {
			return fmt.Errorf("%w: requestId is not valid for %q", ErrInvalidControlMessage, message.Type)
		}
		if err := validateRequestID(message.RequestID); err != nil {
			return err
		}
	}

	if message.requiresProcessID() {
		if message.ProcessID == nil || message.ProcessID.IsZero() {
			return fmt.Errorf("%w: %q requires processId", ErrInvalidControlMessage, message.Type)
		}
	} else if message.ProcessID != nil {
		return fmt.Errorf("%w: processId is not valid for %q", ErrInvalidControlMessage, message.Type)
	}

	if message.Type == MessageScreenSnapshot || message.Type == MessageAttached {
		if message.Sequence == nil {
			return fmt.Errorf("%w: screenSnapshot requires sequence", ErrInvalidControlMessage)
		}
	} else if message.Sequence != nil {
		return fmt.Errorf("%w: sequence is not valid for %q", ErrInvalidControlMessage, message.Type)
	}
	return nil
}

func (message ControlMessage) requiresRequestID() bool {
	switch message.Type {
	case MessageListSubscribe,
		MessageCatalogSnapshot,
		MessageRename,
		MessageRenamed,
		MessageStartAndAttach,
		MessageAttach,
		MessageAttached,
		MessageResize,
		MessageResized,
		MessageDetach,
		MessageDetached,
		MessageCloseWriter,
		MessageWriterClosed,
		MessageClose,
		MessageResnapshot:
		return true
	default:
		return false
	}
}

func (message ControlMessage) requiresProcessID() bool {
	switch message.Type {
	case MessageAttach,
		MessageAttached,
		MessageResize,
		MessageResized,
		MessageDetach,
		MessageDetached,
		MessageClose,
		MessageResnapshot,
		MessageScreenSnapshot,
		MessageRuntimeChanged,
		MessageProcessExited:
		return true
	default:
		return false
	}
}

func validateRequestID(requestID string) error {
	if requestID == "" || len(requestID) > maxRequestIDLength || strings.IndexFunc(requestID, unicode.IsControl) >= 0 {
		return fmt.Errorf("%w: invalid requestId", ErrInvalidControlMessage)
	}
	return nil
}

// MarshalJSON encodes a process identity in canonical UUID form.
func (identity ProcessID) MarshalJSON() ([]byte, error) {
	if identity.IsZero() {
		return nil, ErrInvalidProcessID
	}
	return json.Marshal(identity.String())
}

// UnmarshalJSON validates a canonical UUID-shaped process identity.
func (identity *ProcessID) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return fmt.Errorf("%w: processId must be a string", ErrInvalidProcessID)
	}
	parsed, err := ParseProcessID(value)
	if err != nil {
		return err
	}
	*identity = parsed
	return nil
}

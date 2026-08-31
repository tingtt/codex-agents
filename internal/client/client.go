// Package client implements the local supervisor protocol client.
package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tingtt/codex-agents/internal/protocol"
	"github.com/tingtt/codex-agents/internal/supervisor"
)

var ErrDisconnected = errors.New("supervisor client disconnected")

type RequestError struct {
	Code    string
	Message string
}

func (err *RequestError) Error() string {
	return fmt.Sprintf("supervisor %s: %s", err.Code, err.Message)
}

type AttachmentSnapshot struct {
	ProcessID protocol.ProcessID
	Sequence  uint64
	ANSI      []byte
	Size      protocol.TerminalSize
}

type TerminalDelta struct {
	ProcessID protocol.ProcessID
	Sequence  uint64
	Data      []byte
}

type EventKind uint8

const (
	EventControl EventKind = iota
	EventTerminalDelta
	EventScreenSnapshot
	EventSequenceGap
)

type Event struct {
	Kind     EventKind
	Control  protocol.ControlMessage
	Delta    TerminalDelta
	Snapshot AttachmentSnapshot
	Err      error
}

type Client struct {
	conn       *net.UnixConn
	encoder    *protocol.Encoder
	decoder    *protocol.Decoder
	nextID     atomic.Uint64
	pendingMu  sync.Mutex
	pending    map[string]chan protocol.ControlMessage
	sequenceMu sync.Mutex
	sequences  map[protocol.ProcessID]*protocol.SequenceTracker
	resnapshot map[protocol.ProcessID]bool
	events     chan Event
	done       chan struct{}
	closeOnce  sync.Once
}

func Dial(ctx context.Context, socketPath string) (*Client, error) {
	conn, err := supervisor.DialReady(ctx, socketPath)
	if err != nil {
		return nil, err
	}
	return New(conn), nil
}

// New starts a client over an already handshaken supervisor connection.
func New(conn *net.UnixConn) *Client {
	client := &Client{
		conn: conn, encoder: protocol.NewEncoder(conn), decoder: protocol.NewDecoder(conn),
		pending:    make(map[string]chan protocol.ControlMessage),
		sequences:  make(map[protocol.ProcessID]*protocol.SequenceTracker),
		resnapshot: make(map[protocol.ProcessID]bool),
		events:     make(chan Event, 256), done: make(chan struct{}),
	}
	go client.readLoop()
	return client
}

func (client *Client) Events() <-chan Event  { return client.events }
func (client *Client) Done() <-chan struct{} { return client.done }

func (client *Client) List(ctx context.Context, currentCWD string, allFolders bool) (protocol.CatalogSnapshotBody, error) {
	body, err := protocol.MarshalBody(protocol.ListSubscribeBody{CurrentCWD: currentCWD, AllFolders: allFolders})
	if err != nil {
		return protocol.CatalogSnapshotBody{}, err
	}
	response, err := client.request(ctx, protocol.ControlMessage{Type: protocol.MessageListSubscribe, Body: body})
	if err != nil {
		return protocol.CatalogSnapshotBody{}, err
	}
	if response.Type != protocol.MessageCatalogSnapshot {
		return protocol.CatalogSnapshotBody{}, unexpectedResponse(response, protocol.MessageCatalogSnapshot)
	}
	var snapshot protocol.CatalogSnapshotBody
	if err := protocol.DecodeBody(response, &snapshot); err != nil {
		return protocol.CatalogSnapshotBody{}, err
	}
	return snapshot, nil
}

func (client *Client) Rename(ctx context.Context, threadID, name string) error {
	body, err := protocol.MarshalBody(protocol.RenameBody{ThreadID: threadID, Name: name})
	if err != nil {
		return err
	}
	response, err := client.request(ctx, protocol.ControlMessage{Type: protocol.MessageRename, Body: body})
	if err != nil {
		return err
	}
	if response.Type != protocol.MessageRenamed {
		return unexpectedResponse(response, protocol.MessageRenamed)
	}
	return nil
}

func (client *Client) StartAndAttach(ctx context.Context, threadID, cwd string, size protocol.TerminalSize) (AttachmentSnapshot, error) {
	body, err := protocol.MarshalBody(protocol.StartAndAttachBody{ThreadID: threadID, CWD: cwd, Size: size})
	if err != nil {
		return AttachmentSnapshot{}, err
	}
	response, err := client.request(ctx, protocol.ControlMessage{Type: protocol.MessageStartAndAttach, Body: body})
	if err != nil {
		return AttachmentSnapshot{}, err
	}
	return client.decodeAttached(response)
}

func (client *Client) Attach(ctx context.Context, identity protocol.ProcessID, size protocol.TerminalSize) (AttachmentSnapshot, error) {
	body, err := protocol.MarshalBody(protocol.AttachBody{Size: size})
	if err != nil {
		return AttachmentSnapshot{}, err
	}
	response, err := client.request(ctx, protocol.ControlMessage{Type: protocol.MessageAttach, ProcessID: &identity, Body: body})
	if err != nil {
		return AttachmentSnapshot{}, err
	}
	return client.decodeAttached(response)
}

func (client *Client) Resize(ctx context.Context, identity protocol.ProcessID, size protocol.TerminalSize) error {
	body, err := protocol.MarshalBody(protocol.ResizeBody{Size: size})
	if err != nil {
		return err
	}
	response, err := client.request(ctx, protocol.ControlMessage{Type: protocol.MessageResize, ProcessID: &identity, Body: body})
	if err != nil {
		return err
	}
	if response.Type != protocol.MessageResized {
		return unexpectedResponse(response, protocol.MessageResized)
	}
	return nil
}

func (client *Client) Detach(ctx context.Context, identity protocol.ProcessID) error {
	response, err := client.request(ctx, protocol.ControlMessage{Type: protocol.MessageDetach, ProcessID: &identity})
	if err != nil {
		return err
	}
	if response.Type != protocol.MessageDetached {
		return unexpectedResponse(response, protocol.MessageDetached)
	}
	client.sequenceMu.Lock()
	delete(client.sequences, identity)
	delete(client.resnapshot, identity)
	client.sequenceMu.Unlock()
	return nil
}

// CloseWriter asks the supervisor to revalidate an approved impact token and
// close that writer. force never follows a failed graceful request implicitly.
func (client *Client) CloseWriter(ctx context.Context, impact protocol.WriterImpactToken, force bool) error {
	body, err := protocol.MarshalBody(protocol.CloseWriterBody{Impact: impact, Force: force})
	if err != nil {
		return err
	}
	response, err := client.request(ctx, protocol.ControlMessage{Type: protocol.MessageCloseWriter, Body: body})
	if err != nil {
		return err
	}
	if response.Type != protocol.MessageWriterClosed {
		return unexpectedResponse(response, protocol.MessageWriterClosed)
	}
	return nil
}

func (client *Client) Input(identity protocol.ProcessID, data []byte) error {
	frame, err := protocol.TerminalInputFrame(identity, data)
	if err != nil {
		return err
	}
	if err := client.encoder.WriteFrame(frame); err != nil {
		return fmt.Errorf("write terminal input: %w", err)
	}
	return nil
}

func (client *Client) Close() error {
	client.closeOnce.Do(func() {
		_ = client.conn.Close()
		close(client.done)
	})
	return nil
}

func (client *Client) request(ctx context.Context, message protocol.ControlMessage) (protocol.ControlMessage, error) {
	requestID := fmt.Sprintf("request-%d", client.nextID.Add(1))
	message.RequestID = requestID
	frame, err := protocol.EncodeControl(message)
	if err != nil {
		return protocol.ControlMessage{}, err
	}
	responses := make(chan protocol.ControlMessage, 1)
	client.pendingMu.Lock()
	client.pending[requestID] = responses
	client.pendingMu.Unlock()
	defer func() {
		client.pendingMu.Lock()
		delete(client.pending, requestID)
		client.pendingMu.Unlock()
	}()
	if err := client.encoder.WriteFrame(frame); err != nil {
		return protocol.ControlMessage{}, err
	}
	select {
	case <-ctx.Done():
		return protocol.ControlMessage{}, ctx.Err()
	case <-client.done:
		return protocol.ControlMessage{}, ErrDisconnected
	case response := <-responses:
		if response.Type == protocol.MessageError {
			var body protocol.ErrorBody
			if err := protocol.DecodeBody(response, &body); err != nil {
				return protocol.ControlMessage{}, err
			}
			return protocol.ControlMessage{}, &RequestError{Code: body.Code, Message: body.Message}
		}
		return response, nil
	}
}

func (client *Client) decodeAttached(message protocol.ControlMessage) (AttachmentSnapshot, error) {
	if message.Type != protocol.MessageAttached || message.ProcessID == nil || message.Sequence == nil {
		return AttachmentSnapshot{}, unexpectedResponse(message, protocol.MessageAttached)
	}
	var body protocol.AttachedBody
	if err := protocol.DecodeBody(message, &body); err != nil {
		return AttachmentSnapshot{}, err
	}
	tracker := &protocol.SequenceTracker{}
	tracker.Reset(*message.Sequence)
	client.sequenceMu.Lock()
	client.sequences[*message.ProcessID] = tracker
	client.resnapshot[*message.ProcessID] = false
	client.sequenceMu.Unlock()
	return AttachmentSnapshot{
		ProcessID: *message.ProcessID, Sequence: *message.Sequence,
		ANSI: body.ANSI, Size: body.Size,
	}, nil
}

func (client *Client) readLoop() {
	defer client.Close()
	for {
		frame, err := client.decoder.ReadFrame()
		if err != nil {
			return
		}
		if frame.Kind == protocol.FrameTerminalOutput {
			client.handleTerminalOutput(frame)
			continue
		}
		message, err := protocol.DecodeControl(frame)
		if err != nil {
			return
		}
		if message.RequestID != "" {
			client.pendingMu.Lock()
			responses := client.pending[message.RequestID]
			client.pendingMu.Unlock()
			if responses != nil {
				responses <- message
			}
			continue
		}
		event := Event{Kind: EventControl, Control: message}
		if !client.emit(event) && message.Type == protocol.MessageProcessExited {
			go client.emitUntilClosed(event)
		}
	}
}

func (client *Client) handleTerminalOutput(frame protocol.Frame) {
	identity, sequence, data, err := protocol.ParseTerminalOutput(frame)
	if err != nil {
		client.emit(Event{Kind: EventSequenceGap, Err: err})
		return
	}
	client.sequenceMu.Lock()
	tracker := client.sequences[identity]
	if tracker == nil {
		tracker = &protocol.SequenceTracker{}
		client.sequences[identity] = tracker
	}
	err = tracker.Accept(sequence)
	shouldResnapshot := err != nil && !client.resnapshot[identity]
	if shouldResnapshot {
		client.resnapshot[identity] = true
	}
	client.sequenceMu.Unlock()
	if err != nil {
		client.emit(Event{Kind: EventSequenceGap, Delta: TerminalDelta{ProcessID: identity, Sequence: sequence}, Err: err})
		if shouldResnapshot {
			go client.requestResnapshot(identity)
		}
		return
	}
	if !client.emit(Event{Kind: EventTerminalDelta, Delta: TerminalDelta{ProcessID: identity, Sequence: sequence, Data: data}}) {
		client.sequenceMu.Lock()
		shouldResnapshot = !client.resnapshot[identity]
		if shouldResnapshot {
			client.resnapshot[identity] = true
		}
		client.sequenceMu.Unlock()
		if shouldResnapshot {
			go client.requestResnapshot(identity)
		}
	}
}

func (client *Client) requestResnapshot(identity protocol.ProcessID) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	response, err := client.request(ctx, protocol.ControlMessage{Type: protocol.MessageResnapshot, ProcessID: &identity})
	if err != nil {
		client.clearResnapshotRequest(identity)
		client.emit(Event{Kind: EventSequenceGap, Err: err})
		return
	}
	if response.Type != protocol.MessageScreenSnapshot || response.Sequence == nil {
		client.clearResnapshotRequest(identity)
		client.emit(Event{Kind: EventSequenceGap, Err: unexpectedResponse(response, protocol.MessageScreenSnapshot)})
		return
	}
	var body protocol.AttachedBody
	if err := protocol.DecodeBody(response, &body); err != nil {
		client.clearResnapshotRequest(identity)
		client.emit(Event{Kind: EventSequenceGap, Err: err})
		return
	}
	client.sequenceMu.Lock()
	tracker := client.sequences[identity]
	if tracker == nil {
		tracker = &protocol.SequenceTracker{}
		client.sequences[identity] = tracker
	}
	tracker.Reset(*response.Sequence)
	client.resnapshot[identity] = false
	client.sequenceMu.Unlock()
	event := Event{Kind: EventScreenSnapshot, Snapshot: AttachmentSnapshot{
		ProcessID: identity, Sequence: *response.Sequence, ANSI: body.ANSI, Size: body.Size,
	}}
	if !client.emit(event) {
		client.sequenceMu.Lock()
		client.resnapshot[identity] = true
		client.sequenceMu.Unlock()
		go func() {
			time.Sleep(10 * time.Millisecond)
			client.requestResnapshot(identity)
		}()
	}
}

func (client *Client) clearResnapshotRequest(identity protocol.ProcessID) {
	client.sequenceMu.Lock()
	client.resnapshot[identity] = false
	client.sequenceMu.Unlock()
}

func (client *Client) emit(event Event) bool {
	select {
	case client.events <- event:
		return true
	default:
		return false
	}
}

func (client *Client) emitUntilClosed(event Event) {
	select {
	case client.events <- event:
	case <-client.done:
	}
}

func unexpectedResponse(message protocol.ControlMessage, want protocol.MessageType) error {
	return fmt.Errorf("supervisor response type = %s, want %s", message.Type, want)
}

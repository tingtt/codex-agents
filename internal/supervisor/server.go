package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	processinfo "github.com/tingtt/codex-agents/internal/process"
	"github.com/tingtt/codex-agents/internal/protocol"
	"github.com/tingtt/codex-agents/internal/pty"
	"github.com/tingtt/codex-agents/internal/session"
)

const clientOutboundBuffer = 256

type CatalogProvider interface {
	Load(context.Context, *string) (session.CatalogSnapshot, error)
}

type WriterObservationProvider interface {
	ObserveWriters([]string) map[string]session.WriterObservation
}

type CatalogRenamer interface {
	Rename(context.Context, string, string) error
}

type ManagedCommand func(threadID, cwd string) (*exec.Cmd, error)

// Server connects supervisor protocol requests to catalog and PTY ownership.
type Server struct {
	Broker  *Broker
	Catalog CatalogProvider
	Command ManagedCommand
	// CloseWait bounds post-signal process and lock-release observation.
	CloseWait time.Duration
	nextID    atomic.Uint64
	mu        sync.Mutex
	clients   map[*serverConnection]struct{}
}

type serverConnection struct {
	mu         sync.Mutex
	id         string
	conn       *net.UnixConn
	outbound   chan protocol.Frame
	attachment *ManagedAttachment
	processID  protocol.ProcessID
	subscribed bool
	forwardWG  sync.WaitGroup
}

func NewServer(broker *Broker, catalog CatalogProvider, command ManagedCommand) *Server {
	return &Server{Broker: broker, Catalog: catalog, Command: command, CloseWait: writerCloseWait, clients: make(map[*serverConnection]struct{})}
}

// RunEvents broadcasts broker lifecycle events without letting one slow client
// block PTY drain or other clients.
func (server *Server) RunEvents(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-server.Broker.Events():
			frame, err := event.Frame()
			if err != nil {
				continue
			}
			server.mu.Lock()
			for client := range server.clients {
				if event.Kind == EventProcessExited {
					client.clearAttachment(event.ProcessID)
				}
				if client.subscribed {
					dropIfSlow := event.Kind != EventProcessExited
					if err := client.send(frame, dropIfSlow); err != nil {
						_ = client.conn.Close()
					}
				}
			}
			server.mu.Unlock()
		}
	}
}

// HandleClient serves one already-authenticated and handshaken Unix client.
func (server *Server) HandleClient(ctx context.Context, conn *net.UnixConn) {
	client := &serverConnection{
		id:       fmt.Sprintf("client-%d", server.nextID.Add(1)),
		conn:     conn,
		outbound: make(chan protocol.Frame, clientOutboundBuffer),
	}
	writerDone := make(chan struct{})
	go client.writeLoop(writerDone)
	defer func() {
		server.unregister(client)
		if attachment := client.takeAttachment(); attachment != nil {
			_ = attachment.Detach()
		}
		client.forwardWG.Wait()
		close(client.outbound)
		<-writerDone
	}()

	decoder := protocol.NewDecoder(conn)
	for {
		frame, err := decoder.ReadFrame()
		if err != nil {
			return
		}
		if frame.Kind == protocol.FrameTerminalInput {
			if err := server.handleInput(client, frame); err != nil {
				return
			}
			continue
		}
		message, err := protocol.DecodeControl(frame)
		if err != nil {
			return
		}
		if err := server.handleControl(ctx, client, message); err != nil {
			server.sendError(client, message.RequestID, "requestFailed", err)
		}
	}
}

func (server *Server) handleControl(ctx context.Context, client *serverConnection, message protocol.ControlMessage) error {
	switch message.Type {
	case protocol.MessageListSubscribe:
		return server.handleList(ctx, client, message)
	case protocol.MessageRename:
		return server.handleRename(ctx, client, message)
	case protocol.MessageStartAndAttach:
		return server.handleStart(ctx, client, message)
	case protocol.MessageAttach:
		return server.handleAttach(client, message)
	case protocol.MessageResize:
		return server.handleResize(client, message)
	case protocol.MessageDetach:
		return server.handleDetach(client, message)
	case protocol.MessageCloseWriter:
		return server.handleCloseWriter(ctx, client, message)
	case protocol.MessageResnapshot:
		return server.handleResnapshot(client, message)
	default:
		return fmt.Errorf("unsupported client message %s", message.Type)
	}
}

func (server *Server) handleRename(ctx context.Context, client *serverConnection, message protocol.ControlMessage) error {
	renamer, ok := server.Catalog.(CatalogRenamer)
	if !ok {
		return errors.New("catalog rename is unavailable")
	}
	var request protocol.RenameBody
	if err := protocol.DecodeBody(message, &request); err != nil {
		return err
	}
	threadID, err := canonicalThreadID(request.ThreadID)
	if err != nil {
		return err
	}
	if err := renamer.Rename(ctx, threadID, request.Name); err != nil {
		return err
	}
	frame, err := protocol.EncodeControl(protocol.ControlMessage{Type: protocol.MessageRenamed, RequestID: message.RequestID})
	if err != nil {
		return err
	}
	return client.send(frame, false)
}

const writerCloseWait = 5 * time.Second

var errWriterCloseTimeout = errors.New("writer close timeout")

func (server *Server) handleCloseWriter(ctx context.Context, client *serverConnection, message protocol.ControlMessage) error {
	provider, ok := server.Catalog.(WriterObservationProvider)
	if !ok {
		return errors.New("writer observation is unavailable")
	}
	var request protocol.CloseWriterBody
	if err := protocol.DecodeBody(message, &request); err != nil {
		return err
	}
	expected, err := impactFromToken(request.Impact)
	if err != nil {
		return err
	}
	signal := syscall.SIGTERM
	if request.Force {
		signal = syscall.SIGKILL
	}

	observer := func(context.Context, []string) (processinfo.ImpactSnapshot, error) {
		return server.observeImpact(provider, request.Impact)
	}
	controller := processinfo.NewController(observer)
	if request.Impact.Category == processinfo.CategoryManagedCLI {
		if request.Impact.ManagedID == nil {
			return errors.New("managed writer identity is unavailable")
		}
		managedID := *request.Impact.ManagedID
		controller.Signal = func(_ int, signal syscall.Signal) error {
			return server.Broker.Signal(managedID, expected.Identity, signal)
		}
	} else if request.Impact.ManagedID != nil {
		return errors.New("external writer token contains a managed identity")
	}
	if err := controller.RevalidateAndSignal(ctx, expected, signal); err != nil {
		return err
	}
	if err := server.waitForWriterRelease(ctx, provider, request.Impact); err != nil {
		return err
	}
	body, err := protocol.MarshalBody(protocol.WriterClosedBody{Force: request.Force})
	if err != nil {
		return err
	}
	frame, err := protocol.EncodeControl(protocol.ControlMessage{
		Type: protocol.MessageWriterClosed, RequestID: message.RequestID, Body: body,
	})
	if err != nil {
		return err
	}
	return client.send(frame, false)
}

func impactFromToken(token protocol.WriterImpactToken) (processinfo.ImpactSnapshot, error) {
	threadIDs := append([]string(nil), token.ThreadIDs...)
	for _, threadID := range threadIDs {
		identity, err := protocol.ParseProcessID(threadID)
		if err != nil || identity.String() != threadID {
			return processinfo.ImpactSnapshot{}, errors.New("writer impact contains an invalid thread ID")
		}
	}
	if !slices.IsSorted(threadIDs) || len(slices.Compact(append([]string(nil), threadIDs...))) != len(threadIDs) {
		return processinfo.ImpactSnapshot{}, errors.New("writer impact thread IDs must be sorted and unique")
	}
	return processinfo.ImpactSnapshot{
		Category:   token.Category,
		Identity:   processinfo.Identity{PID: token.PID, StartTime: token.StartTime, UID: token.UID},
		Executable: token.Executable, Command: append([]string(nil), token.Command...), ThreadIDs: threadIDs,
	}, nil
}

func (server *Server) observeImpact(provider WriterObservationProvider, token protocol.WriterImpactToken) (processinfo.ImpactSnapshot, error) {
	observations := provider.ObserveWriters(token.ThreadIDs)
	var owner *session.WriterOwnerEvidence
	for _, threadID := range token.ThreadIDs {
		observation, exists := observations[threadID]
		if !exists || observation.Owner == nil || observation.Writer.State != session.WriterCLI {
			return processinfo.ImpactSnapshot{}, errors.New("writer ownership is no longer direct and complete")
		}
		if owner == nil {
			copy := *observation.Owner
			owner = &copy
		} else if !equalWriterOwner(owner, observation.Owner) {
			return processinfo.ImpactSnapshot{}, errors.New("writer impact has multiple owners")
		}
	}
	if owner == nil {
		return processinfo.ImpactSnapshot{}, errors.New("writer owner is unavailable")
	}
	category := processinfo.CategoryDirectCLI
	if token.Category == processinfo.CategoryManagedCLI {
		if token.ManagedID == nil {
			return processinfo.ImpactSnapshot{}, errors.New("managed writer identity is unavailable")
		}
		record, exists := server.Broker.RecordForOwner(owner.PID, owner.StartTime, owner.UID)
		if !exists || record.ID != *token.ManagedID {
			return processinfo.ImpactSnapshot{}, errors.New("managed writer registry identity changed")
		}
		category = processinfo.CategoryManagedCLI
	}
	return processinfo.ImpactSnapshot{
		Category:   category,
		Identity:   processinfo.Identity{PID: owner.PID, StartTime: owner.StartTime, UID: owner.UID},
		Executable: owner.Executable, Command: append([]string(nil), owner.Command...),
		ThreadIDs: append([]string(nil), owner.ThreadIDs...),
	}, nil
}

func equalWriterOwner(left, right *session.WriterOwnerEvidence) bool {
	return left != nil && right != nil && left.Category == right.Category && left.PID == right.PID &&
		left.StartTime == right.StartTime && left.UID == right.UID && left.Executable == right.Executable &&
		slices.Equal(left.Command, right.Command) && slices.Equal(left.ThreadIDs, right.ThreadIDs)
}

func (server *Server) waitForWriterRelease(ctx context.Context, provider WriterObservationProvider, token protocol.WriterImpactToken) error {
	wait := server.CloseWait
	if wait <= 0 {
		wait = writerCloseWait
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		processGone := errors.Is(processinfo.Matches(processinfo.Identity{
			PID: token.PID, StartTime: token.StartTime, UID: token.UID,
		}), processinfo.ErrProcessNotFound)
		allUnlocked := processGone
		if allUnlocked {
			observations := provider.ObserveWriters(token.ThreadIDs)
			allUnlocked = len(observations) == len(token.ThreadIDs)
			for _, threadID := range token.ThreadIDs {
				observation, exists := observations[threadID]
				if !exists || observation.Writer.State != session.WriterNone || observation.Owner != nil {
					allUnlocked = false
					break
				}
			}
		}
		if allUnlocked {
			if token.ManagedID == nil {
				return nil
			}
			if _, exists := server.Broker.RecordForOwner(token.PID, token.StartTime, token.UID); !exists {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("%w: writer did not exit and release every lock within %s; no force signal was sent", errWriterCloseTimeout, wait)
		case <-ticker.C:
		}
	}
}

func (server *Server) handleList(ctx context.Context, client *serverConnection, message protocol.ControlMessage) error {
	if server.Catalog == nil {
		return errors.New("catalog is unavailable")
	}
	var request protocol.ListSubscribeBody
	if err := protocol.DecodeBody(message, &request); err != nil {
		return err
	}
	var cwd *string
	if !request.AllFolders {
		if !filepath.IsAbs(request.CurrentCWD) {
			return errors.New("current cwd must be absolute")
		}
		cwd = &request.CurrentCWD
	}
	snapshot, err := server.Catalog.Load(ctx, cwd)
	if err != nil {
		return err
	}
	body := protocol.CatalogSnapshotBody{Sessions: make([]protocol.CatalogSession, 0, len(snapshot.Sessions))}
	for _, catalogSession := range snapshot.Sessions {
		projected := protocol.CatalogSession{
			ID: catalogSession.ID, Name: catalogSession.Name, Preview: catalogSession.Preview,
			CWD: catalogSession.CWD, UpdatedAt: catalogSession.UpdatedAt.Unix(),
			AgentState: string(catalogSession.Agent.State), EvidenceLevel: string(catalogSession.Agent.Level),
			WriterState: string(catalogSession.Writer.State), WriterReason: catalogSession.Writer.Source,
		}
		if catalogSession.WriterOwner != nil {
			projected.WriterOwner = projectWriterOwner(catalogSession.WriterOwner)
		}
		if record, managed := server.managedRecord(catalogSession); managed {
			if err := server.Broker.UpdateWriterLocks(record.ID, catalogSession.WriterOwner.ThreadIDs); err != nil {
				body.Warnings = append(body.Warnings, fmt.Sprintf("managed writer locks for %s: %v", catalogSession.ID, err))
				body.Sessions = append(body.Sessions, projected)
				continue
			}
			identity := record.ID
			projected.ManagedID = &identity
			projected.Attached = record.AttachOwner != ""
			projected.WriterState = string(session.WriterManaged)
			projected.WriterReason = "supervisor registry"
		}
		body.Sessions = append(body.Sessions, projected)
	}
	for _, warning := range snapshot.Warnings {
		body.Warnings = append(body.Warnings, warning.Error())
	}
	rawBody, err := protocol.MarshalBody(body)
	if err != nil {
		return err
	}
	frame, err := protocol.EncodeControl(protocol.ControlMessage{
		Type: protocol.MessageCatalogSnapshot, RequestID: message.RequestID, Body: rawBody,
	})
	if err != nil {
		return err
	}
	server.registerSubscribed(client)
	return client.send(frame, false)
}

func (server *Server) handleStart(ctx context.Context, client *serverConnection, message protocol.ControlMessage) error {
	if client.hasAttachment() {
		return errors.New("client already owns an attachment")
	}
	if server.Command == nil || server.Catalog == nil {
		return errors.New("managed launch is unavailable")
	}
	var request protocol.StartAndAttachBody
	if err := protocol.DecodeBody(message, &request); err != nil {
		return err
	}
	if err := request.Size.Validate(); err != nil {
		return err
	}
	if !filepath.IsAbs(request.CWD) {
		return errors.New("managed cwd must be absolute")
	}
	canonical, err := canonicalThreadID(request.ThreadID)
	if err != nil {
		return err
	}
	allFolders := (*string)(nil)
	snapshot, err := server.Catalog.Load(ctx, allFolders)
	if err != nil {
		return err
	}
	matched := false
	for _, candidate := range snapshot.Sessions {
		if candidate.ID == canonical && candidate.CWD == filepath.Clean(request.CWD) && candidate.Writer.State == session.WriterNone {
			matched = true
			break
		}
	}
	if !matched {
		return errors.New("thread and cwd do not match the authoritative catalog")
	}
	command, err := server.Command(canonical, request.CWD)
	if err != nil {
		return err
	}
	record, attachment, screen, err := server.Broker.Start(canonical, command, toPTYSize(request.Size), client.id)
	if err != nil {
		return err
	}
	client.setAttachment(attachment, record.ID)
	return server.sendAttached(client, message.RequestID, screen)
}

func (server *Server) managedRecord(candidate session.Session) (ProcessRecord, bool) {
	owner := candidate.WriterOwner
	if owner == nil || candidate.Writer.State != session.WriterCLI || !slices.Contains(owner.ThreadIDs, candidate.ID) {
		return ProcessRecord{}, false
	}
	record, exists := server.Broker.RecordForThread(candidate.ID)
	if !exists {
		record, exists = server.Broker.RecordForOwner(owner.PID, owner.StartTime, owner.UID)
	}
	if !exists || record.PID != owner.PID || record.StartTime != owner.StartTime || record.UID != owner.UID {
		return ProcessRecord{}, false
	}
	return record, true
}

func projectWriterOwner(owner *session.WriterOwnerEvidence) *protocol.CatalogWriterOwner {
	if owner == nil {
		return nil
	}
	return &protocol.CatalogWriterOwner{
		Category: owner.Category, PID: owner.PID, StartTime: owner.StartTime, UID: owner.UID,
		Executable: owner.Executable, Command: append([]string(nil), owner.Command...),
		ThreadIDs: append([]string(nil), owner.ThreadIDs...),
	}
}

func (server *Server) handleAttach(client *serverConnection, message protocol.ControlMessage) error {
	if client.hasAttachment() {
		return errors.New("client already owns an attachment")
	}
	var request protocol.AttachBody
	if err := protocol.DecodeBody(message, &request); err != nil {
		return err
	}
	if err := request.Size.Validate(); err != nil {
		return err
	}
	attachment, _, err := server.Broker.Attach(*message.ProcessID, client.id)
	if err != nil {
		return err
	}
	if err := attachment.Resize(toPTYSize(request.Size)); err != nil {
		_ = attachment.Detach()
		return err
	}
	client.setAttachment(attachment, *message.ProcessID)
	screen, err := server.Broker.Snapshot(*message.ProcessID)
	if err != nil {
		_ = attachment.Detach()
		client.clearAttachment(*message.ProcessID)
		return err
	}
	return server.sendAttached(client, message.RequestID, screen)
}

func (server *Server) sendAttached(client *serverConnection, requestID string, screen pty.Snapshot) error {
	body, err := protocol.MarshalBody(protocol.AttachedBody{
		ANSI: screen.ANSI(), Size: protocol.TerminalSize{Rows: uint16(screen.Rows), Columns: uint16(screen.Columns)},
	})
	if err != nil {
		return err
	}
	sequence := screen.Sequence
	attachment, identity := client.currentAttachment()
	if attachment == nil || identity.IsZero() {
		return errors.New("managed process exited before attachment was acknowledged")
	}
	frame, err := protocol.EncodeControl(protocol.ControlMessage{
		Type: protocol.MessageAttached, RequestID: requestID, ProcessID: &identity,
		Sequence: &sequence, Body: body,
	})
	if err != nil {
		return err
	}
	if err := client.send(frame, false); err != nil {
		return err
	}
	client.forwardWG.Add(1)
	go func() {
		defer client.forwardWG.Done()
		client.forwardOutput(attachment, identity)
	}()
	return nil
}

func (server *Server) handleResize(client *serverConnection, message protocol.ControlMessage) error {
	attachment, identity := client.currentAttachment()
	if attachment == nil || identity != *message.ProcessID {
		return ErrAttachOwnerMismatch
	}
	var request protocol.ResizeBody
	if err := protocol.DecodeBody(message, &request); err != nil {
		return err
	}
	if err := attachment.Resize(toPTYSize(request.Size)); err != nil {
		return err
	}
	frame, err := protocol.EncodeControl(protocol.ControlMessage{
		Type: protocol.MessageResized, RequestID: message.RequestID, ProcessID: &identity,
	})
	if err != nil {
		return err
	}
	return client.send(frame, false)
}

func (server *Server) handleDetach(client *serverConnection, message protocol.ControlMessage) error {
	attachment, identity := client.currentAttachment()
	if attachment == nil || identity != *message.ProcessID {
		return ErrAttachOwnerMismatch
	}
	if err := attachment.Detach(); err != nil {
		return err
	}
	client.clearAttachment(identity)
	frame, err := protocol.EncodeControl(protocol.ControlMessage{
		Type: protocol.MessageDetached, RequestID: message.RequestID, ProcessID: &identity,
	})
	if err != nil {
		return err
	}
	return client.send(frame, false)
}

func (server *Server) handleResnapshot(client *serverConnection, message protocol.ControlMessage) error {
	attachment, identity := client.currentAttachment()
	if attachment == nil || identity != *message.ProcessID {
		return ErrAttachOwnerMismatch
	}
	screen, err := server.Broker.Snapshot(identity)
	if err != nil {
		return err
	}
	body, err := protocol.MarshalBody(protocol.AttachedBody{
		ANSI: screen.ANSI(), Size: protocol.TerminalSize{Rows: uint16(screen.Rows), Columns: uint16(screen.Columns)},
	})
	if err != nil {
		return err
	}
	sequence := screen.Sequence
	frame, err := protocol.EncodeControl(protocol.ControlMessage{
		Type: protocol.MessageScreenSnapshot, RequestID: message.RequestID,
		ProcessID: &identity, Sequence: &sequence, Body: body,
	})
	if err != nil {
		return err
	}
	return client.send(frame, false)
}

func (server *Server) handleInput(client *serverConnection, frame protocol.Frame) error {
	identity, data, err := protocol.ParseTerminalInput(frame)
	if err != nil {
		return err
	}
	attachment, attachedID := client.currentAttachment()
	if attachment == nil || attachedID != identity {
		return ErrAttachOwnerMismatch
	}
	_, err = attachment.Write(data)
	return err
}

func (server *Server) sendError(client *serverConnection, requestID, code string, requestErr error) {
	if errors.Is(requestErr, errWriterCloseTimeout) {
		code = "writerCloseTimeout"
	}
	body, err := protocol.MarshalBody(protocol.ErrorBody{Code: code, Message: requestErr.Error()})
	if err != nil {
		return
	}
	frame, err := protocol.EncodeControl(protocol.ControlMessage{Type: protocol.MessageError, RequestID: requestID, Body: body})
	if err == nil {
		_ = client.send(frame, false)
	}
}

func (server *Server) registerSubscribed(client *serverConnection) {
	server.mu.Lock()
	client.subscribed = true
	server.clients[client] = struct{}{}
	server.mu.Unlock()
}

func (server *Server) unregister(client *serverConnection) {
	server.mu.Lock()
	delete(server.clients, client)
	server.mu.Unlock()
}

func (client *serverConnection) send(frame protocol.Frame, dropIfSlow bool) error {
	if dropIfSlow {
		select {
		case client.outbound <- frame:
		default:
		}
		return nil
	}
	select {
	case client.outbound <- frame:
		return nil
	default:
		return errors.New("client control queue is full")
	}
}

func (client *serverConnection) writeLoop(done chan<- struct{}) {
	defer close(done)
	encoder := protocol.NewEncoder(client.conn)
	for frame := range client.outbound {
		if encoder.WriteFrame(frame) != nil {
			return
		}
	}
}

func (client *serverConnection) forwardOutput(attachment *ManagedAttachment, identity protocol.ProcessID) {
	for delta := range attachment.Updates() {
		frame, err := protocol.TerminalOutputFrame(identity, delta.Sequence, delta.Data)
		if err != nil {
			return
		}
		_ = client.send(frame, true)
	}
}

func (client *serverConnection) hasAttachment() bool {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.attachment != nil
}

func (client *serverConnection) currentAttachment() (*ManagedAttachment, protocol.ProcessID) {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.attachment, client.processID
}

func (client *serverConnection) setAttachment(attachment *ManagedAttachment, identity protocol.ProcessID) {
	client.mu.Lock()
	client.attachment = attachment
	client.processID = identity
	client.mu.Unlock()
}

func (client *serverConnection) clearAttachment(identity protocol.ProcessID) {
	client.mu.Lock()
	if client.processID == identity {
		client.attachment = nil
		client.processID = protocol.ProcessID{}
	}
	client.mu.Unlock()
}

func (client *serverConnection) takeAttachment() *ManagedAttachment {
	client.mu.Lock()
	defer client.mu.Unlock()
	attachment := client.attachment
	client.attachment = nil
	client.processID = protocol.ProcessID{}
	return attachment
}

func toPTYSize(size protocol.TerminalSize) pty.Size {
	return pty.Size{Rows: size.Rows, Columns: size.Columns}
}

func canonicalThreadID(value string) (string, error) {
	identity, err := protocol.ParseProcessID(value)
	if err != nil {
		return "", err
	}
	return identity.String(), nil
}

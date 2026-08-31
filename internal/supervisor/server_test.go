package supervisor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"

	processinfo "github.com/tingtt/codex-agents/internal/process"
	"github.com/tingtt/codex-agents/internal/protocol"
	"github.com/tingtt/codex-agents/internal/session"
)

const serverManagedThreadID = "123e4567-e89b-12d3-a456-426614174000"

type serverCatalogFixture struct{ snapshot session.CatalogSnapshot }

func (fixture serverCatalogFixture) Load(context.Context, *string) (session.CatalogSnapshot, error) {
	return fixture.snapshot, nil
}

type renameCatalogFixture struct {
	serverCatalogFixture
	threadID string
	name     string
	err      error
}

func (fixture *renameCatalogFixture) Rename(_ context.Context, threadID, name string) error {
	fixture.threadID, fixture.name = threadID, name
	return fixture.err
}

type closeCatalogFixture struct {
	identity         processinfo.Identity
	owner            session.WriterOwnerEvidence
	replacementOwner bool
}

func (fixture *closeCatalogFixture) Load(context.Context, *string) (session.CatalogSnapshot, error) {
	return session.CatalogSnapshot{}, nil
}

func (fixture *closeCatalogFixture) ObserveWriters(threadIDs []string) map[string]session.WriterObservation {
	result := make(map[string]session.WriterObservation, len(threadIDs))
	processAlive := processinfo.Matches(fixture.identity) == nil
	for _, threadID := range threadIDs {
		if processAlive {
			owner := fixture.owner
			result[threadID] = session.WriterObservation{Writer: session.WriterEvidence{State: session.WriterCLI}, Owner: &owner}
		} else if fixture.replacementOwner {
			owner := fixture.owner
			owner.PID++
			result[threadID] = session.WriterObservation{Writer: session.WriterEvidence{State: session.WriterCLI}, Owner: &owner}
		} else {
			result[threadID] = session.WriterObservation{Writer: session.WriterEvidence{State: session.WriterNone}}
		}
	}
	return result
}

func TestManagedProjectionRequiresRegistryAndMatchingRuntimeOwner(t *testing.T) {
	registry := NewRegistry()
	reservation, err := registry.ReserveStart(serverManagedThreadID)
	if err != nil {
		t.Fatal(err)
	}
	managedID, err := protocol.NewProcessID()
	if err != nil {
		t.Fatal(err)
	}
	record := ProcessRecord{
		ID: managedID, ThreadID: serverManagedThreadID, PID: 1234, StartTime: 5678, UID: 501,
		PTYIdentity: "fixture-pty", State: ProcessDetached,
	}
	if err := reservation.Commit(record); err != nil {
		t.Fatal(err)
	}
	server := NewServer(NewBroker(registry, nil), nil, nil)
	registryOnly := session.Session{ID: serverManagedThreadID, Writer: session.WriterEvidence{State: session.WriterCLI}}
	if _, managed := server.managedRecord(registryOnly); managed {
		t.Fatal("registry entry without runtime owner was projected as Managed")
	}
	mismatched := registryOnly
	mismatched.WriterOwner = &session.WriterOwnerEvidence{
		PID: record.PID, StartTime: record.StartTime + 1, UID: record.UID, ThreadIDs: []string{serverManagedThreadID},
	}
	if _, managed := server.managedRecord(mismatched); managed {
		t.Fatal("start-time mismatch was projected as Managed")
	}
	matched := registryOnly
	matched.WriterOwner = &session.WriterOwnerEvidence{
		PID: record.PID, StartTime: record.StartTime, UID: record.UID, ThreadIDs: []string{serverManagedThreadID},
	}
	if got, managed := server.managedRecord(matched); !managed || got.ID != managedID {
		t.Fatalf("matching managed record = %+v managed=%v", got, managed)
	}
}

func TestRenameAcknowledgesOnlySuccessfulCatalogMutation(t *testing.T) {
	fixture := &renameCatalogFixture{}
	server := NewServer(NewBroker(nil, nil), fixture, nil)
	client := &serverConnection{outbound: make(chan protocol.Frame, 1)}
	body, err := protocol.MarshalBody(protocol.RenameBody{ThreadID: serverManagedThreadID, Name: "renamed"})
	if err != nil {
		t.Fatal(err)
	}
	message := protocol.ControlMessage{Type: protocol.MessageRename, RequestID: "rename", Body: body}
	if err := server.handleRename(context.Background(), client, message); err != nil {
		t.Fatal(err)
	}
	if fixture.threadID != serverManagedThreadID || fixture.name != "renamed" {
		t.Fatalf("rename mutation thread=%q name=%q", fixture.threadID, fixture.name)
	}
	response, err := protocol.DecodeControl(<-client.outbound)
	if err != nil || response.Type != protocol.MessageRenamed {
		t.Fatalf("rename response=%+v error=%v", response, err)
	}
	fixture.err = errors.New("mutation failed")
	if err := server.handleRename(context.Background(), client, message); err == nil || len(client.outbound) != 0 {
		t.Fatalf("failed mutation error=%v acknowledgements=%d", err, len(client.outbound))
	}
}

func TestStartAndAttachRejectsWriterWithoutProvenAbsence(t *testing.T) {
	cwd := t.TempDir()
	called := false
	server := NewServer(NewBroker(nil, nil), serverCatalogFixture{snapshot: session.CatalogSnapshot{Sessions: []session.Session{{
		ID: serverManagedThreadID, CWD: cwd, Writer: session.WriterEvidence{State: session.WriterUnknown},
	}}}}, func(string, string) (*exec.Cmd, error) {
		called = true
		return exec.Command("false"), nil
	})
	body, err := protocol.MarshalBody(protocol.StartAndAttachBody{
		ThreadID: serverManagedThreadID, CWD: cwd, Size: protocol.TerminalSize{Rows: 24, Columns: 80},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = server.handleStart(context.Background(), &serverConnection{id: "fixture"}, protocol.ControlMessage{
		Type: protocol.MessageStartAndAttach, RequestID: "request", Body: body,
	})
	if err == nil || called {
		t.Fatalf("unsafe start error=%v commandCalled=%v", err, called)
	}
}

func TestExternalWriterCloseUsesDedicatedHelperAndReleasesEveryImpactLock(t *testing.T) {
	command, identity, executable, argv := startWriterSignalHelper(t, false)
	defer cleanupWriterSignalHelper(command)
	provider, token := closeFixture(identity, executable, argv)
	server := NewServer(NewBroker(nil, nil), provider, nil)
	server.CloseWait = 2 * time.Second
	message := closeWriterMessage(t, token, false)
	client := &serverConnection{outbound: make(chan protocol.Frame, 1)}
	if err := server.handleCloseWriter(context.Background(), client, message); err != nil {
		t.Fatal(err)
	}
	frame := <-client.outbound
	response, err := protocol.DecodeControl(frame)
	if err != nil || response.Type != protocol.MessageWriterClosed {
		t.Fatalf("response=%+v error=%v", response, err)
	}
}

func TestWriterCloseTimeoutNeverAutomaticallyKillsAndForceRevalidates(t *testing.T) {
	command, identity, executable, argv := startWriterSignalHelper(t, true)
	defer cleanupWriterSignalHelper(command)
	provider, token := closeFixture(identity, executable, argv)
	server := NewServer(NewBroker(nil, nil), provider, nil)
	server.CloseWait = 100 * time.Millisecond
	client := &serverConnection{outbound: make(chan protocol.Frame, 1)}
	if err := server.handleCloseWriter(context.Background(), client, closeWriterMessage(t, token, false)); !errors.Is(err, errWriterCloseTimeout) {
		t.Fatalf("SIGTERM error=%v", err)
	}
	if err := processinfo.Matches(identity); err != nil {
		t.Fatalf("helper was automatically killed after timeout: %v", err)
	}
	if err := server.handleCloseWriter(context.Background(), client, closeWriterMessage(t, token, true)); err != nil {
		t.Fatalf("explicit force close: %v", err)
	}
}

func TestWriterCloseDoesNotReportSuccessWhenAnotherOwnerTakesLocks(t *testing.T) {
	command, identity, executable, argv := startWriterSignalHelper(t, false)
	defer cleanupWriterSignalHelper(command)
	provider, token := closeFixture(identity, executable, argv)
	provider.replacementOwner = true
	server := NewServer(NewBroker(nil, nil), provider, nil)
	server.CloseWait = 100 * time.Millisecond
	client := &serverConnection{outbound: make(chan protocol.Frame, 1)}
	if err := server.handleCloseWriter(context.Background(), client, closeWriterMessage(t, token, false)); !errors.Is(err, errWriterCloseTimeout) {
		t.Fatalf("ownership transition error=%v", err)
	}
}

func TestWriterSignalHelper(t *testing.T) {
	if os.Getenv("CODEX_AGENTS_WRITER_SIGNAL_HELPER") != "1" {
		return
	}
	if os.Getenv("CODEX_AGENTS_IGNORE_TERM") == "1" {
		signal.Ignore(syscall.SIGTERM)
	}
	ready := os.NewFile(3, "ready")
	_, _ = ready.Write([]byte{1})
	_ = ready.Close()
	if os.Getenv("CODEX_AGENTS_IGNORE_TERM") == "1" {
		for {
			time.Sleep(time.Hour)
		}
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM)
	<-signals
	os.Exit(0)
}

func startWriterSignalHelper(t *testing.T, ignoreTerm bool) (*exec.Cmd, processinfo.Identity, string, []string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-test.run=TestWriterSignalHelper")
	command.Env = append(os.Environ(), "CODEX_AGENTS_WRITER_SIGNAL_HELPER=1")
	if ignoreTerm {
		command.Env = append(command.Env, "CODEX_AGENTS_IGNORE_TERM=1")
	}
	command.ExtraFiles = []*os.File{writer}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	ready := make([]byte, 1)
	if _, err := reader.Read(ready); err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	identity, err := processinfo.Observe(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = command.Wait() }()
	return command, identity, executable, append([]string(nil), command.Args...)
}

func cleanupWriterSignalHelper(command *exec.Cmd) {
	if command == nil || command.Process == nil {
		return
	}
	_ = command.Process.Kill()
}

func closeFixture(identity processinfo.Identity, executable string, argv []string) (*closeCatalogFixture, protocol.WriterImpactToken) {
	threadIDs := []string{
		"123e4567-e89b-12d3-a456-426614174000",
		"223e4567-e89b-12d3-a456-426614174000",
	}
	owner := session.WriterOwnerEvidence{
		Category: "directCLI", PID: identity.PID, StartTime: identity.StartTime, UID: identity.UID,
		Executable: executable, Command: append([]string(nil), argv...), ThreadIDs: append([]string(nil), threadIDs...),
	}
	provider := &closeCatalogFixture{identity: identity, owner: owner}
	return provider, protocol.WriterImpactToken{
		Category: processinfo.CategoryDirectCLI, PID: identity.PID, StartTime: identity.StartTime, UID: identity.UID,
		Executable: executable, Command: append([]string(nil), argv...), ThreadIDs: threadIDs,
	}
}

func closeWriterMessage(t *testing.T, token protocol.WriterImpactToken, force bool) protocol.ControlMessage {
	t.Helper()
	body, err := protocol.MarshalBody(protocol.CloseWriterBody{Impact: token, Force: force})
	if err != nil {
		t.Fatal(err)
	}
	return protocol.ControlMessage{Type: protocol.MessageCloseWriter, RequestID: "close", Body: body}
}

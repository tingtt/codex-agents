//go:build integration && (darwin || linux)

package client

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	processinfo "github.com/tingtt/codex-agents/internal/process"
	"github.com/tingtt/codex-agents/internal/protocol"
	"github.com/tingtt/codex-agents/internal/session"
	"github.com/tingtt/codex-agents/internal/supervisor"
	"golang.org/x/sys/unix"
)

const (
	verticalSliceHelperEnv = "CODEX_AGENTS_VERTICAL_SLICE_HELPER"
	verticalThreadID       = "123e4567-e89b-12d3-a456-426614174000"
	verticalForkThreadID   = "223e4567-e89b-12d3-a456-426614174000"
)

type verticalCatalog struct {
	cwd    string
	broker *supervisor.Broker
	mu     sync.Mutex
	name   string
}

func (catalog *verticalCatalog) Load(context.Context, *string) (session.CatalogSnapshot, error) {
	sessions := []session.Session{
		{ID: verticalThreadID, CWD: catalog.cwd, Writer: session.WriterEvidence{State: session.WriterNone}},
		{ID: verticalForkThreadID, CWD: catalog.cwd, Writer: session.WriterEvidence{State: session.WriterNone}},
	}
	if record, managed := catalog.broker.RecordForThread(verticalThreadID); managed {
		threadIDs := append([]string(nil), record.WriterLocks...)
		if len(threadIDs) == 0 {
			threadIDs = []string{verticalThreadID}
		}
		for index := range sessions {
			for _, threadID := range threadIDs {
				if sessions[index].ID != threadID {
					continue
				}
				sessions[index].Writer = session.WriterEvidence{State: session.WriterCLI, Source: "fixture runtime"}
				sessions[index].WriterOwner = &session.WriterOwnerEvidence{
					Category: "directCLI", PID: record.PID, StartTime: record.StartTime, UID: record.UID,
					Executable: "/fixture/codex", Command: []string{"codex", "resume"}, ThreadIDs: append([]string(nil), threadIDs...),
				}
			}
		}
	}
	return session.CatalogSnapshot{Sessions: sessions}, nil
}

func (catalog *verticalCatalog) Rename(_ context.Context, _ string, name string) error {
	catalog.mu.Lock()
	catalog.name = name
	catalog.mu.Unlock()
	return nil
}

func TestManagedVerticalSliceThirtyCycles(t *testing.T) {
	cwd := t.TempDir()
	broker := supervisor.NewBroker(supervisor.NewRegistry(), nil)
	broker.SetWatchdogCommand(func() *exec.Cmd {
		command := exec.Command(os.Args[0], "-test.run=TestVerticalSliceHelper", "--")
		command.Env = append(os.Environ(), verticalSliceHelperEnv+"=watchdog", "GORACE=atexit_sleep_ms=0")
		return command
	})
	catalog := &verticalCatalog{cwd: cwd, broker: broker}
	server := supervisor.NewServer(broker, catalog, func(string, string) (*exec.Cmd, error) {
		command := exec.Command(os.Args[0], "-test.run=TestVerticalSliceHelper")
		command.Env = append(os.Environ(), verticalSliceHelperEnv+"=child", "GORACE=atexit_sleep_ms=0")
		return command, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go server.RunEvents(ctx)
	client, serverDone := connectVerticalClient(t, ctx, server)
	defer func() {
		_ = client.Close()
		<-serverDone
	}()
	size := protocol.TerminalSize{Rows: 8, Columns: 80}
	if err := client.Rename(ctx, verticalThreadID, "renamed through supervisor"); err != nil {
		t.Fatalf("rename through supervisor: %v", err)
	}
	catalog.mu.Lock()
	renamed := catalog.name
	catalog.mu.Unlock()
	if renamed != "renamed through supervisor" {
		t.Fatalf("catalog rename = %q", renamed)
	}

	for cycle := range 30 {
		listed, err := client.List(ctx, cwd, false)
		if err != nil {
			t.Fatalf("cycle %d list: %v", cycle, err)
		}
		if len(listed.Sessions) != 2 {
			t.Fatalf("cycle %d rows=%d, want 2", cycle, len(listed.Sessions))
		}
		attached, err := client.StartAndAttach(ctx, verticalThreadID, cwd, size)
		if err != nil {
			t.Fatalf("cycle %d start: %v", cycle, err)
		}
		if err := client.Detach(ctx, attached.ProcessID); err != nil {
			t.Fatalf("cycle %d detach: %v", cycle, err)
		}
		listed, err = client.List(ctx, cwd, false)
		if err != nil {
			t.Fatalf("cycle %d detached list: %v", cycle, err)
		}
		assertManagedRow(t, cycle, listed.Sessions[0], attached.ProcessID, false)

		if err := broker.UpdateWriterLocks(attached.ProcessID, []string{verticalThreadID, verticalForkThreadID}); err != nil {
			t.Fatalf("cycle %d update fork locks: %v", cycle, err)
		}
		listed, err = client.List(ctx, cwd, false)
		if err != nil {
			t.Fatalf("cycle %d fork list: %v", cycle, err)
		}
		assertManagedRow(t, cycle, listed.Sessions[0], attached.ProcessID, false)
		assertManagedRow(t, cycle, listed.Sessions[1], attached.ProcessID, false)

		reattached, err := client.Attach(ctx, attached.ProcessID, protocol.TerminalSize{Rows: 10, Columns: 100})
		if err != nil {
			t.Fatalf("cycle %d reattach: %v", cycle, err)
		}
		if reattached.ProcessID != attached.ProcessID {
			t.Fatalf("cycle %d reattach identity changed", cycle)
		}
		if cycle == 0 {
			_ = client.Close()
			<-serverDone
			client, serverDone = connectVerticalClient(t, ctx, server)
			listed, err = client.List(ctx, cwd, false)
			if err != nil {
				t.Fatalf("list after attached client disconnect: %v", err)
			}
			assertManagedRow(t, cycle, listed.Sessions[0], attached.ProcessID, false)
			reattached, err = client.Attach(ctx, attached.ProcessID, size)
			if err != nil {
				t.Fatalf("reattach after client disconnect: %v", err)
			}
			assertSecondClientRejected(t, ctx, server, cwd, attached.ProcessID, size)
		}
		if err := client.Input(attached.ProcessID, []byte("quit\n")); err != nil {
			t.Fatalf("cycle %d quit input: %v", cycle, err)
		}
		waitForProcessExit(t, client.Events(), attached.ProcessID)
	}
}

func assertManagedRow(t *testing.T, cycle int, row protocol.CatalogSession, identity protocol.ProcessID, attached bool) {
	t.Helper()
	if row.ManagedID == nil || *row.ManagedID != identity || row.WriterState != string(session.WriterManaged) || row.Attached != attached {
		t.Fatalf("cycle %d managed row = %+v", cycle, row)
	}
}

func assertSecondClientRejected(t *testing.T, ctx context.Context, server *supervisor.Server, cwd string, identity protocol.ProcessID, size protocol.TerminalSize) {
	t.Helper()
	second, done := connectVerticalClient(t, ctx, server)
	if _, err := second.List(ctx, cwd, false); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Attach(ctx, identity, size); err == nil {
		t.Fatal("second client attached while the first client owned the PTY")
	}
	_ = second.Close()
	<-done
}

func connectVerticalClient(t *testing.T, ctx context.Context, server *supervisor.Server) (*Client, <-chan struct{}) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	connections := make([]*net.UnixConn, 0, 2)
	for index, fd := range fds {
		file := os.NewFile(uintptr(fd), fmt.Sprintf("vertical-socket-%d", index))
		connection, err := net.FileConn(file)
		_ = file.Close()
		if err != nil {
			t.Fatal(err)
		}
		unixConnection, ok := connection.(*net.UnixConn)
		if !ok {
			t.Fatalf("socketpair connection = %T", connection)
		}
		connections = append(connections, unixConnection)
	}
	done := make(chan struct{})
	go func() {
		server.HandleClient(ctx, connections[1])
		_ = connections[1].Close()
		close(done)
	}()
	return New(connections[0]), done
}

func waitForProcessExit(t *testing.T, events <-chan Event, identity protocol.ProcessID) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case event := <-events:
			if event.Kind == EventControl && event.Control.Type == protocol.MessageProcessExited && event.Control.ProcessID != nil && *event.Control.ProcessID == identity {
				return
			}
		case <-timer.C:
			t.Fatalf("processExited for %s did not arrive", identity)
		}
	}
}

func TestVerticalSliceHelper(t *testing.T) {
	switch os.Getenv(verticalSliceHelperEnv) {
	case "watchdog":
		if err := processinfo.RunWatchdog(argumentsAfterSeparator(os.Args)); err != nil {
			os.Exit(10)
		}
		os.Exit(0)
	case "child":
		fmt.Fprint(os.Stdout, "\x1b[?1049h\x1b[1;1Hready")
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			if scanner.Text() == "quit" {
				return
			}
		}
		if err := scanner.Err(); err != nil && !errors.Is(err, os.ErrClosed) {
			os.Exit(11)
		}
	}
}

func argumentsAfterSeparator(arguments []string) []string {
	for index, argument := range arguments {
		if argument == "--" {
			return arguments[index+1:]
		}
	}
	return nil
}

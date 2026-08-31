//go:build integration && (darwin || linux)

package supervisor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	processinfo "github.com/tingtt/codex-agents/internal/process"
	"github.com/tingtt/codex-agents/internal/pty"
)

const (
	brokerHelperEnvironment = "CODEX_AGENTS_BROKER_HELPER"
	brokerLaunchFileEnv     = "CODEX_AGENTS_BROKER_LAUNCH_FILE"
)

func TestBrokerConcurrentStartDetachReattachAndExit(t *testing.T) {
	runtimeDirectory := filepath.Join(t.TempDir(), "runtime")
	store, err := NewStateStore(runtimeDirectory, uint32(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry()
	broker := NewBroker(registry, store)
	broker.SetWatchdogCommand(func() *exec.Cmd {
		command := exec.Command(os.Args[0], "-test.run=TestBrokerHelperProcess", "--")
		command.Env = append(os.Environ(), brokerHelperEnvironment+"=watchdog")
		return command
	})
	launchFile := filepath.Join(t.TempDir(), "launches")

	type startResult struct {
		record     ProcessRecord
		attachment *ManagedAttachment
		err        error
	}
	const callers = 20
	results := make(chan startResult, callers)
	gate := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(callers)
	for range callers {
		go func() {
			defer wg.Done()
			<-gate
			record, attachment, _, err := broker.Start(
				registryThreadID,
				brokerHelperCommand(launchFile),
				pty.Size{Rows: 8, Columns: 80},
				"client-a",
			)
			results <- startResult{record: record, attachment: attachment, err: err}
		}()
	}
	close(gate)
	wg.Wait()
	close(results)

	var winner startResult
	successes := 0
	for result := range results {
		if result.err == nil {
			successes++
			winner = result
			continue
		}
		if !errors.Is(result.err, ErrStartReserved) && !errors.Is(result.err, ErrThreadManaged) {
			t.Errorf("concurrent Start() error = %v", result.err)
		}
	}
	if successes != 1 {
		t.Fatalf("successful child starts = %d, want 1", successes)
	}
	waitForLaunchCount(t, launchFile, 1)
	if err := broker.ShutdownAllowed(); !errors.Is(err, ErrActiveManagedProcesses) {
		t.Fatalf("ShutdownAllowed() error = %v, want ErrActiveManagedProcesses", err)
	}

	firstCounter := waitForBrokerCounter(t, winner.attachment, 1)
	pid := winner.record.PID
	if err := winner.attachment.Detach(); err != nil {
		t.Fatal(err)
	}
	if _, err := winner.attachment.Write([]byte("ignored\n")); !errors.Is(err, ErrAttachOwnerMismatch) {
		t.Fatalf("detached Write() error = %v, want ErrAttachOwnerMismatch", err)
	}
	if err := processSignalZero(pid); err != nil {
		t.Fatalf("child exited after detach: %v", err)
	}
	time.Sleep(80 * time.Millisecond)

	second, snapshot, err := broker.Attach(winner.record.ID, "client-b")
	if err != nil {
		t.Fatal(err)
	}
	if counter := counterFromBrokerSnapshot(snapshot); counter <= firstCounter {
		t.Fatalf("counter did not advance while detached: before=%d after=%d", firstCounter, counter)
	}
	if _, _, err := broker.Attach(winner.record.ID, "client-c"); !errors.Is(err, pty.ErrAlreadyAttached) {
		t.Fatalf("second Attach() error = %v, want ErrAlreadyAttached", err)
	}
	if _, err := second.Write([]byte("quit\n")); err != nil {
		t.Fatal(err)
	}
	waitForRuntimeEvent(t, broker.Events(), EventProcessExited, winner.record.ID)
	if err := broker.ShutdownAllowed(); err != nil {
		t.Fatalf("ShutdownAllowed() after exit: %v", err)
	}
	if records := registry.List(); len(records) != 0 {
		t.Fatalf("registry after child exit = %+v, want empty", records)
	}
}

func TestBrokerSignalRequiresExactManagedIdentity(t *testing.T) {
	broker := NewBroker(NewRegistry(), nil)
	broker.SetWatchdogCommand(func() *exec.Cmd {
		command := exec.Command(os.Args[0], "-test.run=TestBrokerHelperProcess", "--")
		command.Env = append(os.Environ(), brokerHelperEnvironment+"=watchdog")
		return command
	})
	launchFile := filepath.Join(t.TempDir(), "launches")
	record, _, _, err := broker.Start(registryThreadID, brokerHelperCommand(launchFile), pty.Size{Rows: 8, Columns: 80}, "")
	if err != nil {
		t.Fatal(err)
	}
	waitForLaunchCount(t, launchFile, 1)
	identity := processinfo.Identity{PID: record.PID, StartTime: record.StartTime, UID: record.UID}
	mismatch := identity
	mismatch.StartTime++
	if err := broker.Signal(record.ID, mismatch, syscall.SIGTERM); !errors.Is(err, processinfo.ErrProcessIdentityMismatch) {
		t.Fatalf("mismatched managed signal error=%v", err)
	}
	if err := processinfo.Matches(identity); err != nil {
		t.Fatalf("mismatched signal reached child: %v", err)
	}
	if err := broker.Signal(record.ID, identity, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitForRuntimeEvent(t, broker.Events(), EventProcessExited, record.ID)
}

func TestBrokerHelperProcess(t *testing.T) {
	mode := os.Getenv(brokerHelperEnvironment)
	if mode == "watchdog" {
		if err := processinfo.RunWatchdog(argumentsAfterBrokerSeparator(os.Args)); err != nil {
			os.Exit(10)
		}
		os.Exit(0)
	}
	if mode != "1" {
		return
	}
	launchFile := os.Getenv(brokerLaunchFileEnv)
	file, err := os.OpenFile(launchFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(2)
	}
	_, _ = file.WriteString("started\n")
	_ = file.Close()

	fmt.Fprint(os.Stdout, "\x1b[?1049h")
	commands := make(chan string)
	go func() {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			commands <- scanner.Text()
		}
		close(commands)
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	counter := 0
	for {
		select {
		case command, open := <-commands:
			if !open || command == "quit" {
				return
			}
		case <-ticker.C:
			counter++
			fmt.Fprintf(os.Stdout, "\x1b[1;1Hcounter:%06d", counter)
		}
	}
}

func argumentsAfterBrokerSeparator(arguments []string) []string {
	for index, argument := range arguments {
		if argument == "--" {
			return arguments[index+1:]
		}
	}
	return nil
}

func brokerHelperCommand(launchFile string) *exec.Cmd {
	command := exec.Command(os.Args[0], "-test.run=TestBrokerHelperProcess")
	command.Env = append(os.Environ(), brokerHelperEnvironment+"=1", brokerLaunchFileEnv+"="+launchFile)
	return command
}

func waitForLaunchCount(t *testing.T, path string, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && strings.Count(string(data), "started\n") == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	data, _ := os.ReadFile(path)
	t.Fatalf("launch markers = %q, want %d", data, want)
}

func waitForBrokerCounter(t *testing.T, attachment *ManagedAttachment, minimum int) int {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case delta, open := <-attachment.Updates():
			if !open {
				t.Fatal("attachment closed before counter output")
			}
			text := string(delta.Data)
			if index := strings.LastIndex(text, "counter:"); index >= 0 && len(text) >= index+14 {
				counter, err := strconv.Atoi(text[index+8 : index+14])
				if err == nil && counter >= minimum {
					return counter
				}
			}
		case <-deadline.C:
			t.Fatal("counter output did not arrive")
		}
	}
}

func counterFromBrokerSnapshot(snapshot pty.Snapshot) int {
	display := strings.Join(snapshot.Display(), "\n")
	index := strings.Index(display, "counter:")
	if index < 0 || len(display) < index+14 {
		return 0
	}
	counter, _ := strconv.Atoi(display[index+8 : index+14])
	return counter
}

func waitForRuntimeEvent(t *testing.T, events <-chan RuntimeEvent, kind RuntimeEventKind, identity [16]byte) RuntimeEvent {
	t.Helper()
	context, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		select {
		case event := <-events:
			if event.Kind == kind && event.ProcessID == identity {
				return event
			}
		case <-context.Done():
			t.Fatalf("runtime event %s did not arrive", kind)
		}
	}
}

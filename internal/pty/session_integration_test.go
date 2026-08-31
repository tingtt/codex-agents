//go:build integration && (darwin || linux)

package pty

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	creackpty "github.com/creack/pty"
)

const helperEnvironment = "CODEX_AGENTS_PTY_HELPER"

func TestDetachedSessionDrainsBurstOutput(t *testing.T) {
	command := helperCommand(t, "burst", strconv.Itoa(32<<20))
	session, err := Start(command, Size{Rows: 8, Columns: 80})
	if err != nil {
		t.Fatalf("start session: %v", err)
	}

	// Race instrumentation makes the 32 MiB virtual-screen feed substantially
	// slower; keep the same throughput contract rather than shrinking the burst.
	waitContext, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := session.Wait(waitContext); err != nil {
		t.Fatalf("wait for burst helper: %v", err)
	}
	if display := strings.Join(session.Snapshot().Display(), "\n"); !strings.Contains(display, "BURST-SENTINEL") {
		t.Fatalf("final screen does not contain sentinel: %q", display)
	}
	if _, _, err := session.Attach(); err != ErrSessionExited {
		t.Fatalf("attach after exit error = %v, want %v", err, ErrSessionExited)
	}
}

func TestDetachReattachAndResizeUseSamePTY(t *testing.T) {
	command := helperCommand(t, "interactive")
	session, err := Start(command, Size{Rows: 6, Columns: 40})
	if err != nil {
		t.Fatalf("start session: %v", err)
	}

	first, initial, err := session.Attach()
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if _, _, err := session.Attach(); err != ErrAlreadyAttached {
		t.Fatalf("second attach error = %v, want %v", err, ErrAlreadyAttached)
	}
	firstCounter := waitForCounter(t, session, initial, 1)
	pid := session.PID()

	if err := first.Detach(); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if _, err := first.Write([]byte("ignored\n")); err != ErrNotAttachOwner {
		t.Fatalf("detached input error = %v, want %v", err, ErrNotAttachOwner)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("child is not alive after detach: %v", err)
	}

	time.Sleep(80 * time.Millisecond)
	second, restored, err := session.Attach()
	if err != nil {
		t.Fatalf("reattach: %v", err)
	}
	secondCounter := counterFromSnapshot(t, restored)
	if secondCounter <= firstCounter {
		t.Fatalf("counter did not advance while detached: before=%d after=%d", firstCounter, secondCounter)
	}
	if session.PID() != pid {
		t.Fatalf("PID changed across reattach: before=%d after=%d", pid, session.PID())
	}

	if err := second.Resize(Size{Rows: 10, Columns: 50}); err != nil {
		t.Fatalf("resize: %v", err)
	}
	if _, err := second.Write([]byte("size\n")); err != nil {
		t.Fatalf("request size: %v", err)
	}
	waitForDisplay(t, session, "size:50x10")

	if _, err := second.Write([]byte("quit\n")); err != nil {
		t.Fatalf("request quit: %v", err)
	}
	waitContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := session.Wait(waitContext); err != nil {
		t.Fatalf("wait for interactive helper: %v", err)
	}
}

func TestPTYHelperProcess(t *testing.T) {
	if os.Getenv(helperEnvironment) != "1" {
		return
	}
	arguments := argumentsAfterSeparator(os.Args)
	if len(arguments) == 0 {
		os.Exit(2)
	}

	switch arguments[0] {
	case "burst":
		bytes, err := strconv.ParseInt(arguments[1], 10, 64)
		if err != nil {
			os.Exit(2)
		}
		if _, err := io.CopyN(os.Stdout, repeatingReader('x'), bytes); err != nil {
			os.Exit(3)
		}
		fmt.Fprint(os.Stdout, "\rBURST-SENTINEL\n")
	case "interactive":
		runInteractiveHelper()
	default:
		os.Exit(2)
	}
	os.Exit(0)
}

func helperCommand(t *testing.T, arguments ...string) *exec.Cmd {
	t.Helper()
	commandArguments := []string{"-test.run=TestPTYHelperProcess", "--"}
	commandArguments = append(commandArguments, arguments...)
	command := exec.Command(os.Args[0], commandArguments...)
	command.Env = append(os.Environ(), helperEnvironment+"=1")
	return command
}

func runInteractiveHelper() {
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
			if command == "size" {
				size, err := creackpty.GetsizeFull(os.Stdin)
				if err != nil {
					fmt.Fprintf(os.Stdout, "\x1b[3;1Hsize-error:%v", err)
					continue
				}
				fmt.Fprintf(os.Stdout, "\x1b[3;1Hsize:%dx%d", size.Cols, size.Rows)
			}
		case <-ticker.C:
			counter++
			fmt.Fprintf(os.Stdout, "\x1b[1;1Hcounter:%06d", counter)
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

type repeatingReader byte

func (r repeatingReader) Read(destination []byte) (int, error) {
	for index := range destination {
		destination[index] = byte(r)
	}
	return len(destination), nil
}

func waitForCounter(t *testing.T, session *Session, initial Snapshot, minimum int) int {
	t.Helper()
	if counter := counterFromSnapshot(t, initial); counter >= minimum {
		return counter
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snapshot := session.Snapshot()
		if counter := counterFromSnapshot(t, snapshot); counter >= minimum {
			return counter
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("counter did not appear")
	return 0
}

func counterFromSnapshot(t *testing.T, snapshot Snapshot) int {
	t.Helper()
	display := strings.Join(snapshot.Display(), "\n")
	index := strings.Index(display, "counter:")
	if index < 0 || len(display) < index+14 {
		return 0
	}
	counter, err := strconv.Atoi(display[index+8 : index+14])
	if err != nil {
		return 0
	}
	return counter
}

func waitForDisplay(t *testing.T, session *Session, expected string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(strings.Join(session.Snapshot().Display(), "\n"), expected) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("screen did not contain %q: %q", expected, strings.Join(session.Snapshot().Display(), "\n"))
}

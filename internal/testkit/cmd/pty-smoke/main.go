//go:build manual

// Command pty-smoke exercises the PTY detach and reattach path with a real
// Codex CLI process. It intentionally does not record terminal output.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	creackpty "github.com/creack/pty"
	"github.com/tingtt/codex-agents/internal/pty"
	"github.com/tingtt/codex-agents/internal/tui"
	"golang.org/x/term"
)

const reattachDelay = time.Second

const (
	disableKeyboardEnhancement = "CODEX_TUI_DISABLE_KEYBOARD_ENHANCEMENT"
	resetKeyboardReporting     = "\x1b[<u\x1b[>4;0m"
	defaultTerminalRows        = 24
	defaultTerminalColumns     = 80
)

type outputEvent struct {
	attachment *pty.Attachment
	delta      pty.Delta
	closed     bool
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "pty-smoke: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	arguments := argumentsAfterSeparator(os.Args)
	if len(arguments) == 0 || filepath.Base(arguments[0]) != "codex" {
		return errors.New("usage: task smoke:pty -- codex [codex arguments]")
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return errors.New("stdin and stdout must be terminals")
	}

	size, err := creackpty.GetsizeFull(os.Stdout)
	if err != nil {
		return fmt.Errorf("read terminal size: %w", err)
	}
	size = usableTerminalSize(size)
	command := exec.Command(arguments[0], arguments[1:]...)
	// The M1 detach contract intercepts the legacy single-byte Ctrl+] value.
	// Codex keyboard enhancement would encode it as a multi-byte CSI-u event.
	command.Env = environmentWith(os.Environ(), disableKeyboardEnhancement, "1")
	command.Dir, err = os.Getwd()
	if err != nil {
		return fmt.Errorf("read working directory: %w", err)
	}

	session, err := pty.Start(command, pty.Size{Rows: size.Rows, Columns: size.Cols})
	if err != nil {
		return err
	}

	original, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		return fmt.Errorf("enable raw terminal mode: %w", err)
	}
	_, _ = os.Stdout.WriteString(resetKeyboardReporting)
	defer func() {
		_, _ = os.Stdout.WriteString(resetKeyboardReporting + "\x1b[0m\x1b[?25h\x1b[?1049l")
		_ = term.Restore(int(os.Stdin.Fd()), original)
	}()

	attachment, snapshot, err := session.Attach()
	if err != nil {
		return err
	}
	if _, err := os.Stdout.Write(snapshot.ANSI()); err != nil {
		return fmt.Errorf("render initial snapshot: %w", err)
	}

	input := make(chan byte, 256)
	inputErrors := make(chan error, 1)
	go readInput(input, inputErrors)

	output := make(chan outputEvent, 256)
	streamOutput(attachment, output)
	resizeSignals := make(chan os.Signal, 1)
	signal.Notify(resizeSignals, syscall.SIGWINCH)
	defer signal.Stop(resizeSignals)
	filter := tui.NewDetachKeyFilter(tui.DefaultDetachWindow)
	var timer *time.Timer
	var deadline <-chan time.Time
	expectedSequence := snapshot.Sequence + 1

	for {
		select {
		case character := <-input:
			actions := filter.Push(time.Now(), character)
			resetTimer(&timer, &deadline, filter)
			for _, action := range actions {
				if action.Kind == tui.DetachSession {
					attachment, expectedSequence, err = detachAndReattach(session, attachment, original, output)
					if err != nil {
						return err
					}
					continue
				}
				if _, err := attachment.Write([]byte{action.Byte}); err != nil {
					return fmt.Errorf("forward input: %w", err)
				}
			}
		case readErr := <-inputErrors:
			return fmt.Errorf("read terminal input: %w", readErr)
		case now := <-deadline:
			deadline = nil
			for _, action := range filter.Flush(now) {
				if action.Kind != tui.DetachSession {
					continue
				}
				attachment, expectedSequence, err = detachAndReattach(session, attachment, original, output)
				if err != nil {
					return err
				}
			}
		case event := <-output:
			if event.attachment != attachment {
				continue
			}
			if event.closed {
				waitContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				return session.Wait(waitContext)
			}
			if event.delta.Sequence != expectedSequence {
				snapshot = session.Snapshot()
				if _, err := os.Stdout.Write(snapshot.ANSI()); err != nil {
					return fmt.Errorf("render replacement snapshot: %w", err)
				}
				expectedSequence = snapshot.Sequence + 1
				continue
			}
			if _, err := os.Stdout.Write(event.delta.Data); err != nil {
				return fmt.Errorf("render terminal delta: %w", err)
			}
			expectedSequence++
		case <-resizeSignals:
			currentSize, sizeErr := creackpty.GetsizeFull(os.Stdout)
			if sizeErr != nil {
				return fmt.Errorf("read resized terminal size: %w", sizeErr)
			}
			if err := attachment.Resize(pty.Size{Rows: currentSize.Rows, Columns: currentSize.Cols}); err != nil {
				return fmt.Errorf("forward terminal resize: %w", err)
			}
		}
	}
}

func detachAndReattach(
	session *pty.Session,
	attachment *pty.Attachment,
	original *term.State,
	output chan<- outputEvent,
) (*pty.Attachment, uint64, error) {
	if err := attachment.Detach(); err != nil {
		return nil, 0, fmt.Errorf("detach: %w", err)
	}
	_, _ = os.Stdout.WriteString(resetKeyboardReporting + "\x1b[0m\x1b[?25h\x1b[?1049l")
	if err := term.Restore(int(os.Stdin.Fd()), original); err != nil {
		return nil, 0, fmt.Errorf("restore terminal after detach: %w", err)
	}
	fmt.Fprintf(os.Stderr, "\nDetached from PID %d; reattaching in %s...\n", session.PID(), reattachDelay)
	time.Sleep(reattachDelay)
	if _, err := term.MakeRaw(int(os.Stdin.Fd())); err != nil {
		return nil, 0, fmt.Errorf("restore raw mode for reattach: %w", err)
	}

	next, snapshot, err := session.Attach()
	if err != nil {
		return nil, 0, fmt.Errorf("reattach: %w", err)
	}
	if _, err := os.Stdout.Write(snapshot.ANSI()); err != nil {
		return nil, 0, fmt.Errorf("render reattach snapshot: %w", err)
	}
	streamOutput(next, output)
	return next, snapshot.Sequence + 1, nil
}

func readInput(output chan<- byte, failures chan<- error) {
	buffer := make([]byte, 256)
	for {
		count, err := os.Stdin.Read(buffer)
		for _, character := range buffer[:count] {
			output <- character
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				failures <- err
			}
			return
		}
	}
}

func streamOutput(attachment *pty.Attachment, output chan<- outputEvent) {
	go func() {
		for delta := range attachment.Updates() {
			output <- outputEvent{attachment: attachment, delta: delta}
		}
		output <- outputEvent{attachment: attachment, closed: true}
	}()
}

func resetTimer(timer **time.Timer, deadline *<-chan time.Time, filter *tui.DetachKeyFilter) {
	if *timer != nil {
		(*timer).Stop()
	}
	if !filter.Pending() {
		*deadline = nil
		return
	}
	delay := time.Until(filter.Deadline())
	if delay < 0 {
		delay = 0
	}
	*timer = time.NewTimer(delay)
	*deadline = (*timer).C
}

func argumentsAfterSeparator(arguments []string) []string {
	for index, argument := range arguments {
		if argument == "--" {
			return arguments[index+1:]
		}
	}
	return nil
}

func environmentWith(environment []string, key string, value string) []string {
	prefix := key + "="
	updated := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		updated = append(updated, entry)
	}
	return append(updated, prefix+value)
}

func usableTerminalSize(size *creackpty.Winsize) *creackpty.Winsize {
	if size.Rows == 0 {
		size.Rows = defaultTerminalRows
	}
	if size.Cols == 0 {
		size.Cols = defaultTerminalColumns
	}
	return size
}

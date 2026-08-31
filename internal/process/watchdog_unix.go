//go:build darwin || linux

package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

const watchdogDisarmByte = 'D'

// Watchdog is a dedicated helper whose inherited pipe closes if its owner
// daemon disappears. Darwin uses it to terminate an otherwise orphaned child.
type Watchdog struct {
	control *os.File
	done    <-chan error
}

// StartWatchdog starts command as the dedicated helper for target. command may
// include a test-specific argument prefix; identity and inherited FD follow it.
func StartWatchdog(command *exec.Cmd, target Identity) (*Watchdog, error) {
	if command == nil {
		return nil, errors.New("watchdog command is required")
	}
	if err := Matches(target); err != nil {
		return nil, fmt.Errorf("validate watchdog target: %w", err)
	}
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create watchdog control pipe: %w", err)
	}
	fd := 3 + len(command.ExtraFiles)
	command.ExtraFiles = append(command.ExtraFiles, readEnd)
	command.Args = append(command.Args,
		strconv.Itoa(target.PID),
		strconv.FormatUint(target.StartTime, 10),
		strconv.FormatUint(uint64(target.UID), 10),
		strconv.Itoa(fd),
	)
	if err := command.Start(); err != nil {
		_ = readEnd.Close()
		_ = writeEnd.Close()
		return nil, fmt.Errorf("start watchdog helper: %w", err)
	}
	_ = readEnd.Close()
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	return &Watchdog{control: writeEnd, done: done}, nil
}

// Disarm tells the watchdog that the child ended through a supervised path.
func (watchdog *Watchdog) Disarm(ctx context.Context) error {
	if watchdog == nil || watchdog.control == nil {
		return nil
	}
	_, writeErr := watchdog.control.Write([]byte{watchdogDisarmByte})
	closeErr := watchdog.control.Close()
	watchdog.control = nil
	select {
	case waitErr := <-watchdog.done:
		return errors.Join(writeErr, closeErr, waitErr)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RunWatchdog parses StartWatchdog arguments, waits for disarm or owner EOF,
// revalidates the target identity, and sends SIGTERM only after unexpected EOF.
func RunWatchdog(arguments []string) error {
	if len(arguments) != 4 {
		return fmt.Errorf("watchdog requires PID, start time, UID, and control FD")
	}
	pid, err := strconv.Atoi(arguments[0])
	if err != nil || pid <= 0 {
		return fmt.Errorf("invalid watchdog PID %q", arguments[0])
	}
	startTime, err := strconv.ParseUint(arguments[1], 10, 64)
	if err != nil || startTime == 0 {
		return fmt.Errorf("invalid watchdog start time %q", arguments[1])
	}
	uid, err := strconv.ParseUint(arguments[2], 10, 32)
	if err != nil {
		return fmt.Errorf("invalid watchdog UID %q", arguments[2])
	}
	fd, err := strconv.Atoi(arguments[3])
	if err != nil || fd < 3 {
		return fmt.Errorf("invalid watchdog control FD %q", arguments[3])
	}
	control := os.NewFile(uintptr(fd), "watchdog-control")
	if control == nil {
		return errors.New("watchdog control FD is unavailable")
	}
	defer control.Close()

	buffer := []byte{0}
	count, readErr := control.Read(buffer)
	if count == 1 && buffer[0] == watchdogDisarmByte {
		return nil
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return fmt.Errorf("read watchdog control: %w", readErr)
	}
	if count != 0 {
		return errors.New("invalid watchdog control message")
	}
	target := Identity{PID: pid, StartTime: startTime, UID: uint32(uid)}
	if err := Matches(target); errors.Is(err, ErrProcessNotFound) {
		return nil
	} else if err != nil {
		return fmt.Errorf("refuse to signal changed watchdog target: %w", err)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("terminate orphaned child: %w", err)
	}
	return nil
}

package appserver

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

const commandShutdownTimeout = 2 * time.Second

// ProxyCommand connects stdio to the installed Codex control-socket proxy.
func ProxyCommand(codexPath string) (*exec.Cmd, error) {
	if codexPath == "" {
		return nil, errors.New("codex binary path is required")
	}
	return exec.Command(codexPath, "app-server", "proxy"), nil
}

// IsolatedCommand starts a dedicated stable app-server stdio process.
func IsolatedCommand(codexPath string) (*exec.Cmd, error) {
	if codexPath == "" {
		return nil, errors.New("codex binary path is required")
	}
	return exec.Command(codexPath, "app-server", "--stdio"), nil
}

// CommandTransport adapts either command mode to the same JSON-RPC transport.
type CommandTransport struct {
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	command   *exec.Cmd
	done      <-chan error
	closeOnce sync.Once
	closeErr  error
}

// StartCommand starts an app-server command without routing its output to logs.
func StartCommand(command *exec.Cmd) (*CommandTransport, error) {
	if command == nil {
		return nil, errors.New("app-server command is required")
	}
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open app-server stdin: %w", err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("open app-server stdout: %w", err)
	}
	command.Stderr = nil
	if err := command.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("start app-server: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	return &CommandTransport{stdin: stdin, stdout: stdout, command: command, done: done}, nil
}

func (transport *CommandTransport) Read(data []byte) (int, error) {
	return transport.stdout.Read(data)
}

func (transport *CommandTransport) Write(data []byte) (int, error) {
	return transport.stdin.Write(data)
}

// Close asks the child to exit through stdin EOF, then kills only this isolated
// transport process if it does not stop within the bounded timeout.
func (transport *CommandTransport) Close() error {
	transport.closeOnce.Do(func() {
		stdinErr := transport.stdin.Close()
		var waitErr error
		select {
		case waitErr = <-transport.done:
		case <-time.After(commandShutdownTimeout):
			killErr := transport.command.Process.Kill()
			waitErr = <-transport.done
			waitErr = errors.Join(killErr, waitErr)
		}
		stdoutErr := transport.stdout.Close()
		transport.closeErr = errors.Join(normalizeCloseError(stdinErr), normalizeExitError(waitErr), normalizeCloseError(stdoutErr))
	})
	return transport.closeErr
}

func normalizeCloseError(err error) error {
	if errors.Is(err, os.ErrClosed) {
		return nil
	}
	return err
}

func normalizeExitError(err error) error {
	var exitError *exec.ExitError
	if errors.As(err, &exitError) && exitError.ProcessState != nil && exitError.ProcessState.ExitCode() == 0 {
		return nil
	}
	return err
}

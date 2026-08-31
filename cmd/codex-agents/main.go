// Command codex-agents starts the session manager client or its hidden local
// supervisor helpers.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/tingtt/codex-agents/internal/appserver"
	clientapi "github.com/tingtt/codex-agents/internal/client"
	processinfo "github.com/tingtt/codex-agents/internal/process"
	runtimeinfo "github.com/tingtt/codex-agents/internal/runtime"
	"github.com/tingtt/codex-agents/internal/session"
	"github.com/tingtt/codex-agents/internal/supervisor"
	"github.com/tingtt/codex-agents/internal/tui"
)

const (
	clientName        = "codex-agents"
	daemonIdleTimeout = 30 * time.Second
)

var clientVersion = "0.1.0-dev"

func main() {
	if err := run(os.Args); err != nil {
		fmt.Fprintf(os.Stderr, "codex-agents: %v\n", err)
		os.Exit(1)
	}
}

func run(arguments []string) error {
	if len(arguments) == 2 && arguments[1] == "--version" {
		fmt.Printf("codex-agents %s\n", clientVersion)
		return nil
	}
	if len(arguments) >= 2 {
		switch arguments[1] {
		case "__watchdog":
			return processinfo.RunWatchdog(arguments[2:])
		case "__daemon":
			if len(arguments) != 3 {
				return errors.New("supervisor daemon requires its runtime directory")
			}
			return runDaemon(arguments[2])
		}
	}
	return runClient()
}

func runClient() error {
	runtimeDirectory := defaultRuntimeDirectory()
	uid := uint32(os.Getuid())
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate current executable: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	connection, err := supervisor.ConnectOrStart(ctx, runtimeDirectory, uid, func(context.Context) error {
		return startDaemonProcess(executable, runtimeDirectory)
	})
	if err != nil {
		return err
	}
	client := clientapi.New(connection)
	defer client.Close()
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("read current working directory: %w", err)
	}
	actions := tui.SupervisorActions(client)
	overview := tui.NewOverviewModel(cwd, tui.Capabilities{
		Open: true, Rename: true, Close: true,
	}, actions)
	model := tui.NewRootModel(overview, client)
	_, err = tea.NewProgram(model).Run()
	return err
}

func runDaemon(runtimeDirectory string) error {
	uid := uint32(os.Getuid())
	listener, err := supervisor.ListenSecure(runtimeDirectory, uid)
	if err != nil {
		return err
	}
	store, err := supervisor.NewStateStore(runtimeDirectory, uid)
	if err != nil {
		_ = listener.Close()
		return err
	}
	codexPath, err := exec.LookPath("codex")
	if err != nil {
		_ = listener.Close()
		return fmt.Errorf("find codex CLI: %w", err)
	}
	writerProbe := &runtimeinfo.WriterLockProbe{}
	service := appserver.NewService(func(ctx context.Context) (*appserver.Client, error) {
		command, commandErr := appserver.IsolatedCommand(codexPath)
		if commandErr != nil {
			return nil, commandErr
		}
		transport, startErr := appserver.StartCommand(command)
		if startErr != nil {
			return nil, startErr
		}
		client := appserver.NewClient(transport)
		initialized, initializeErr := client.Initialize(ctx, clientName, clientVersion)
		if initializeErr != nil {
			_ = client.Close()
			return nil, initializeErr
		}
		writerProbe.SetCodexHome(initialized.CodexHome)
		return client, nil
	})
	defer service.Close()
	catalog := &session.Catalog{API: service, WriterProbe: writerProbe}
	broker := supervisor.NewBroker(supervisor.NewRegistry(), store)
	executable, err := os.Executable()
	if err != nil {
		_ = listener.Close()
		return fmt.Errorf("locate supervisor executable: %w", err)
	}
	broker.SetWatchdogCommand(func() *exec.Cmd { return exec.Command(executable, "__watchdog") })
	server := supervisor.NewServer(broker, catalog, func(threadID, cwd string) (*exec.Cmd, error) {
		command := exec.Command(codexPath, "resume", threadID)
		command.Dir = filepath.Clean(cwd)
		command.Env = environmentWith(os.Environ(), "CODEX_TUI_DISABLE_KEYBOARD_ENHANCEMENT", "1")
		return command, nil
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go server.RunEvents(ctx)
	daemon := &supervisor.Daemon{
		Listener: listener, IdleTimeout: daemonIdleTimeout,
		ActiveProcesses: broker.HasActiveProcesses, HandleClient: server.HandleClient,
	}
	err = daemon.Serve(ctx)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func defaultRuntimeDirectory() string {
	if configured := os.Getenv("CODEX_AGENTS_RUNTIME_DIR"); filepath.IsAbs(configured) {
		return filepath.Clean(configured)
	}
	return filepath.Join(os.TempDir(), "codex-agents-"+strconv.Itoa(os.Getuid()))
}

func environmentWith(environment []string, key, value string) []string {
	prefix := key + "="
	updated := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		if !strings.HasPrefix(entry, prefix) {
			updated = append(updated, entry)
		}
	}
	return append(updated, prefix+value)
}

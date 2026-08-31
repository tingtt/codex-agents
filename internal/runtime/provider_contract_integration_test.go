//go:build integration && (darwin || linux)

package runtime

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/tingtt/codex-agents/internal/session"
	"golang.org/x/sys/unix"
)

const runtimeOwnerHelperEnv = "CODEX_AGENTS_RUNTIME_OWNER_HELPER"

func TestPlatformOwnerProviderContract(t *testing.T) {
	home := t.TempDir()
	directory := filepath.Join(home, writerLockDirectory)
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, writerCoordinationLock), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, writerProbeThreadID+".lock")
	helperPath := filepath.Join(home, "codex")
	executableData, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperPath, executableData, 0o700); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(helperPath, "-test.run=TestRuntimeOwnerHelper", "--", path)
	command.Env = append(os.Environ(), runtimeOwnerHelperEnv+"=1", "GORACE=atexit_sleep_ms=0")
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = command.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || line != "locked\n" {
		t.Fatalf("lock helper readiness=%q error=%v", line, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	owners, err := platformOwnerProvider().Owners(path, info)
	if err != nil {
		t.Fatal(err)
	}
	if len(owners) != 1 {
		t.Fatalf("owners=%+v, want one", owners)
	}
	owner := owners[0]
	if owner.Identity.PID != command.Process.Pid || owner.Identity.UID != uint32(os.Getuid()) || owner.Identity.StartTime == 0 || owner.Executable == "" || len(owner.Command) == 0 {
		t.Fatalf("owner evidence=%+v", owner)
	}
	probe := NewWriterLockProbe(platformOwnerProvider())
	probe.SetCodexHome(home)
	observation := probe.ObserveWriters([]string{writerProbeThreadID})[writerProbeThreadID]
	if observation.Writer.State != session.WriterCLI || observation.Owner == nil || observation.Owner.PID != command.Process.Pid {
		t.Fatalf("platform direct CLI classification=%+v", observation)
	}
}

func TestRuntimeOwnerHelper(t *testing.T) {
	if os.Getenv(runtimeOwnerHelperEnv) != "1" {
		return
	}
	arguments := argumentsAfterRuntimeSeparator(os.Args)
	if len(arguments) != 1 {
		os.Exit(2)
	}
	file, err := os.OpenFile(arguments[0], os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		os.Exit(3)
	}
	defer file.Close()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
		os.Exit(4)
	}
	defer unix.Flock(int(file.Fd()), unix.LOCK_UN)
	fmt.Println("locked")
	buffer := make([]byte, 1)
	_, _ = os.Stdin.Read(buffer)
}

func argumentsAfterRuntimeSeparator(arguments []string) []string {
	for index, argument := range arguments {
		if argument == "--" {
			return arguments[index+1:]
		}
	}
	return nil
}

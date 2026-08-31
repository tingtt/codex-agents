//go:build integration && darwin

package process

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	watchdogTestModeEnv = "CODEX_AGENTS_WATCHDOG_TEST_MODE"
	watchdogLockEnv     = "CODEX_AGENTS_WATCHDOG_LOCK"
	watchdogReadyEnv    = "CODEX_AGENTS_WATCHDOG_READY"
	watchdogPIDFileEnv  = "CODEX_AGENTS_WATCHDOG_PID_FILE"
)

func TestDarwinWatchdogDisarmLeavesTargetAlive(t *testing.T) {
	identity, err := Observe(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0], "-test.run=TestDarwinWatchdogSubprocess", "--")
	command.Env = append(os.Environ(), watchdogTestModeEnv+"=watchdog")
	watchdog, err := StartWatchdog(command, identity)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := watchdog.Disarm(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Matches(identity); err != nil {
		t.Fatalf("disarmed watchdog changed target: %v", err)
	}
}

func TestDarwinWatchdogTerminatesOrphanAndReleasesLock(t *testing.T) {
	root := t.TempDir()
	lockPath := filepath.Join(root, "writer.lock")
	readyPath := filepath.Join(root, "ready")
	pidPath := filepath.Join(root, "pid")
	daemon := exec.Command(os.Args[0], "-test.run=TestDarwinWatchdogSubprocess")
	daemon.Env = append(os.Environ(),
		watchdogTestModeEnv+"=daemon",
		watchdogLockEnv+"="+lockPath,
		watchdogReadyEnv+"="+readyPath,
		watchdogPIDFileEnv+"="+pidPath,
	)
	if err := daemon.Run(); err != nil {
		t.Fatalf("run fake daemon: %v", err)
	}

	data, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if lockAvailable(lockPath) {
			if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("inspect orphan child: %v", err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("watchdog did not terminate orphan child and release writer lock")
}

func TestDarwinWatchdogSubprocess(t *testing.T) {
	switch os.Getenv(watchdogTestModeEnv) {
	case "watchdog":
		arguments := argumentsAfterTestSeparator(os.Args)
		if err := RunWatchdog(arguments); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	case "target":
		file, err := os.OpenFile(os.Getenv(watchdogLockEnv), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil || unix.Flock(int(file.Fd()), unix.LOCK_EX) != nil {
			os.Exit(3)
		}
		if err := os.WriteFile(os.Getenv(watchdogReadyEnv), []byte("ready"), 0o600); err != nil {
			os.Exit(4)
		}
		select {}
	case "daemon":
		target := exec.Command(os.Args[0], "-test.run=TestDarwinWatchdogSubprocess")
		target.Env = append(os.Environ(),
			watchdogTestModeEnv+"=target",
			watchdogLockEnv+"="+os.Getenv(watchdogLockEnv),
			watchdogReadyEnv+"="+os.Getenv(watchdogReadyEnv),
		)
		target.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := target.Start(); err != nil {
			os.Exit(5)
		}
		if !waitForFile(os.Getenv(watchdogReadyEnv), 3*time.Second) {
			_ = target.Process.Kill()
			os.Exit(6)
		}
		identity, err := Observe(target.Process.Pid)
		if err != nil {
			_ = target.Process.Kill()
			os.Exit(7)
		}
		command := exec.Command(os.Args[0], "-test.run=TestDarwinWatchdogSubprocess", "--")
		command.Env = append(os.Environ(), watchdogTestModeEnv+"=watchdog")
		if _, err := StartWatchdog(command, identity); err != nil {
			_ = target.Process.Kill()
			os.Exit(8)
		}
		if err := os.WriteFile(os.Getenv(watchdogPIDFileEnv), []byte(strconv.Itoa(target.Process.Pid)), 0o600); err != nil {
			_ = target.Process.Kill()
			os.Exit(9)
		}
		os.Exit(0)
	}
}

func argumentsAfterTestSeparator(arguments []string) []string {
	for index, argument := range arguments {
		if argument == "--" {
			return arguments[index+1:]
		}
	}
	return nil
}

func waitForFile(path string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func lockAvailable(path string) bool {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer file.Close()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return false
	}
	_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
	return true
}

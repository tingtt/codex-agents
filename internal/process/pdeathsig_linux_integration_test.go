//go:build integration && linux

package process

import (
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
	pdeathTestModeEnv = "CODEX_AGENTS_PDEATH_TEST_MODE"
	pdeathLockEnv     = "CODEX_AGENTS_PDEATH_LOCK"
	pdeathReadyEnv    = "CODEX_AGENTS_PDEATH_READY"
	pdeathPIDFileEnv  = "CODEX_AGENTS_PDEATH_PID_FILE"
)

func TestLinuxParentDeathSignalTerminatesChildAndReleasesLock(t *testing.T) {
	root := t.TempDir()
	lockPath := filepath.Join(root, "writer.lock")
	readyPath := filepath.Join(root, "ready")
	pidPath := filepath.Join(root, "pid")
	daemon := exec.Command(os.Args[0], "-test.run=TestLinuxParentDeathSignalSubprocess")
	daemon.Env = append(os.Environ(),
		pdeathTestModeEnv+"=daemon",
		pdeathLockEnv+"="+lockPath,
		pdeathReadyEnv+"="+readyPath,
		pdeathPIDFileEnv+"="+pidPath,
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
		if linuxLockAvailable(lockPath) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("parent-death signal did not terminate child and release writer lock")
}

func TestLinuxParentDeathSignalSubprocess(t *testing.T) {
	switch os.Getenv(pdeathTestModeEnv) {
	case "target":
		file, err := os.OpenFile(os.Getenv(pdeathLockEnv), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil || unix.Flock(int(file.Fd()), unix.LOCK_EX) != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(os.Getenv(pdeathReadyEnv), []byte("ready"), 0o600); err != nil {
			os.Exit(3)
		}
		select {}
	case "daemon":
		target := exec.Command(os.Args[0], "-test.run=TestLinuxParentDeathSignalSubprocess")
		target.Env = append(os.Environ(),
			pdeathTestModeEnv+"=target",
			pdeathLockEnv+"="+os.Getenv(pdeathLockEnv),
			pdeathReadyEnv+"="+os.Getenv(pdeathReadyEnv),
		)
		ConfigureChild(target)
		if err := target.Start(); err != nil {
			os.Exit(4)
		}
		if !waitForLinuxFile(os.Getenv(pdeathReadyEnv), 3*time.Second) {
			_ = target.Process.Kill()
			os.Exit(5)
		}
		if err := os.WriteFile(os.Getenv(pdeathPIDFileEnv), []byte(strconv.Itoa(target.Process.Pid)), 0o600); err != nil {
			_ = target.Process.Kill()
			os.Exit(6)
		}
		os.Exit(0)
	}
}

func waitForLinuxFile(path string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func linuxLockAvailable(path string) bool {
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

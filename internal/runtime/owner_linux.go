//go:build linux

package runtime

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	processinfo "github.com/tingtt/codex-agents/internal/process"
	"golang.org/x/sys/unix"
)

type linuxOwnerProvider struct {
	procRoot string
}

func platformOwnerProvider() OwnerProvider {
	return &linuxOwnerProvider{procRoot: "/proc"}
}

func (provider *linuxOwnerProvider) Owners(path string, expected os.FileInfo) ([]ProcessEvidence, error) {
	current, err := os.Stat(path)
	if err != nil || !os.SameFile(expected, current) {
		return nil, errors.New("writer lock changed during owner discovery")
	}
	stat, ok := expected.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, errors.New("writer lock device identity is unavailable")
	}
	data, err := os.ReadFile(filepath.Join(provider.procRoot, "locks"))
	if err != nil {
		return nil, fmt.Errorf("read proc locks: %w", err)
	}
	pids, err := parseProcLocks(data, unix.Major(uint64(stat.Dev)), unix.Minor(uint64(stat.Dev)), stat.Ino)
	if err != nil {
		return nil, err
	}
	owners := make([]ProcessEvidence, 0, len(pids))
	for _, pid := range pids {
		if !provider.referencesFile(pid, expected) {
			continue
		}
		identity, err := processinfo.Observe(pid)
		if err != nil {
			continue
		}
		executable, err := os.Readlink(filepath.Join(provider.procRoot, strconv.Itoa(pid), "exe"))
		if err != nil {
			continue
		}
		commandData, err := os.ReadFile(filepath.Join(provider.procRoot, strconv.Itoa(pid), "cmdline"))
		if err != nil {
			continue
		}
		command := splitNullArguments(commandData)
		if len(command) == 0 || processinfo.Matches(identity) != nil {
			continue
		}
		owners = append(owners, ProcessEvidence{Identity: identity, Executable: executable, Command: command})
	}
	current, err = os.Stat(path)
	if err != nil || !os.SameFile(expected, current) {
		return nil, errors.New("writer lock changed after owner discovery")
	}
	return owners, nil
}

func (provider *linuxOwnerProvider) referencesFile(pid int, expected os.FileInfo) bool {
	entries, err := os.ReadDir(filepath.Join(provider.procRoot, strconv.Itoa(pid), "fd"))
	if err != nil {
		return false
	}
	for _, entry := range entries {
		info, err := os.Stat(filepath.Join(provider.procRoot, strconv.Itoa(pid), "fd", entry.Name()))
		if err == nil && os.SameFile(expected, info) {
			return true
		}
	}
	return false
}

func parseProcLocks(data []byte, deviceMajor, deviceMinor uint32, inode uint64) ([]int, error) {
	pids := make([]int, 0)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || slicesContain(fields, "->") {
			continue
		}
		if len(fields) < 6 {
			return nil, errors.New("proc locks returned a truncated record")
		}
		pid, err := strconv.Atoi(fields[4])
		if err != nil || pid <= 0 {
			return nil, errors.New("proc locks returned an invalid PID")
		}
		var major, minor uint32
		var lockInode uint64
		if _, err := fmt.Sscanf(fields[5], "%x:%x:%d", &major, &minor, &lockInode); err != nil {
			return nil, errors.New("proc locks returned an invalid device identity")
		}
		if major == deviceMajor && minor == deviceMinor && lockInode == inode {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

func splitNullArguments(data []byte) []string {
	parts := bytes.Split(bytes.TrimRight(data, "\x00"), []byte{0})
	arguments := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) > 0 {
			arguments = append(arguments, string(part))
		}
	}
	return arguments
}

func slicesContain(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

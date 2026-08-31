//go:build darwin

package process

import (
	"errors"
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// Observe reads stable identity evidence for a Darwin process.
func Observe(pid int) (Identity, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if errors.Is(err, syscall.ESRCH) {
		return Identity{}, ErrProcessNotFound
	}
	if err != nil {
		// Darwin commonly reports EIO for a PID that vanished between the
		// sysctl name lookup and data copy. Confirm absence before reducing it
		// to the stable not-found contract.
		if killErr := syscall.Kill(pid, 0); errors.Is(killErr, syscall.ESRCH) {
			return Identity{}, ErrProcessNotFound
		}
		return Identity{}, fmt.Errorf("observe Darwin process %d: %w", pid, err)
	}
	if info.Proc.P_pid != int32(pid) {
		return Identity{}, ErrProcessNotFound
	}
	started := info.Proc.P_starttime
	startTime := uint64(started.Sec)*1_000_000_000 + uint64(started.Usec)*1_000
	return Identity{PID: pid, StartTime: startTime, UID: info.Eproc.Ucred.Uid}, nil
}

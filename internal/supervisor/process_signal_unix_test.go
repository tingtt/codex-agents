//go:build integration && (darwin || linux)

package supervisor

import "syscall"

func processSignalZero(pid int) error {
	return syscall.Kill(pid, 0)
}

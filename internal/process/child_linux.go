//go:build linux

package process

import (
	"os/exec"
	"syscall"
)

// ConfigureChild binds a Linux child to daemon death with SIGTERM. creack/pty
// augments the same SysProcAttr with Setsid and Setctty during launch.
func ConfigureChild(command *exec.Cmd) {
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.Pdeathsig = syscall.SIGTERM
}

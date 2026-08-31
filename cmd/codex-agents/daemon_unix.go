//go:build darwin || linux

package main

import (
	"fmt"
	"os/exec"
	"syscall"
)

func startDaemonProcess(executable, runtimeDirectory string) error {
	command := exec.Command(executable, "__daemon", runtimeDirectory)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return fmt.Errorf("start detached supervisor: %w", err)
	}
	if err := command.Process.Release(); err != nil {
		return fmt.Errorf("release detached supervisor: %w", err)
	}
	return nil
}

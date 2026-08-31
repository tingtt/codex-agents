//go:build darwin

package process

import "os/exec"

// ConfigureChild is a no-op on Darwin; a dedicated watchdog process owns the
// daemon-death contract because Darwin has no parent-death signal.
func ConfigureChild(*exec.Cmd) {}

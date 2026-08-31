package process

import (
	"context"
	"os/exec"
)

// ChildGuard binds a managed child to the daemon lifecycle.
type ChildGuard interface {
	Disarm(context.Context) error
}

// WatchdogCommand creates a fresh dedicated helper command.
type WatchdogCommand func() *exec.Cmd

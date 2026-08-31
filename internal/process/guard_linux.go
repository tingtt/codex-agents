//go:build linux

package process

import "context"

type parentDeathSignalGuard struct{}

func (parentDeathSignalGuard) Disarm(context.Context) error { return nil }

// GuardChild returns the Pdeathsig guard configured before Linux child launch.
func GuardChild(Identity, WatchdogCommand) (ChildGuard, error) {
	return parentDeathSignalGuard{}, nil
}

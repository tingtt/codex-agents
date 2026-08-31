//go:build darwin

package process

import "errors"

// GuardChild starts the Darwin watchdog required for every managed child.
func GuardChild(target Identity, command WatchdogCommand) (ChildGuard, error) {
	if command == nil {
		return nil, errors.New("darwin managed child requires a watchdog command")
	}
	return StartWatchdog(command(), target)
}

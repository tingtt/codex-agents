//go:build darwin || linux

package process

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"syscall"
)

const (
	CategoryManagedCLI = "managedCLI"
	CategoryDirectCLI  = "directCLI"
)

// ImpactSnapshot is the complete immutable evidence approved by a user before
// signaling one writer process.
type ImpactSnapshot struct {
	Category   string
	Identity   Identity
	Executable string
	Command    []string
	ThreadIDs  []string
}

type SnapshotObserver func(context.Context, []string) (ImpactSnapshot, error)
type ProcessSignal func(int, syscall.Signal) error

// Controller re-observes every approved field immediately before signaling.
type Controller struct {
	Observe    SnapshotObserver
	Match      func(Identity) error
	Signal     ProcessSignal
	CurrentUID func() uint32
}

func NewController(observer SnapshotObserver) *Controller {
	return &Controller{
		Observe: observer, Match: Matches,
		Signal:     func(pid int, signal syscall.Signal) error { return syscall.Kill(pid, signal) },
		CurrentUID: func() uint32 { return uint32(os.Getuid()) },
	}
}

// RevalidateAndSignal sends only SIGTERM or explicitly requested SIGKILL after
// a complete snapshot equality check and a final PID identity match.
func (controller *Controller) RevalidateAndSignal(ctx context.Context, expected ImpactSnapshot, signal syscall.Signal) error {
	if controller == nil || controller.Observe == nil || controller.Match == nil || controller.Signal == nil || controller.CurrentUID == nil {
		return errors.New("process controller is incomplete")
	}
	if signal != syscall.SIGTERM && signal != syscall.SIGKILL {
		return errors.New("unsupported writer signal")
	}
	if err := validateImpactSnapshot(expected); err != nil {
		return err
	}
	actual, err := controller.Observe(ctx, expected.ThreadIDs)
	if err != nil {
		return fmt.Errorf("re-observe writer impact: %w", err)
	}
	if !equalImpactSnapshot(expected, actual) {
		return errors.New("writer impact changed after confirmation")
	}
	if expected.Identity.UID != controller.CurrentUID() {
		return errors.New("writer process is not owned by the current user")
	}
	if err := controller.Match(expected.Identity); err != nil {
		return fmt.Errorf("revalidate writer process identity: %w", err)
	}
	if err := controller.Signal(expected.Identity.PID, signal); err != nil {
		return fmt.Errorf("signal writer process: %w", err)
	}
	return nil
}

func validateImpactSnapshot(snapshot ImpactSnapshot) error {
	if snapshot.Category != CategoryManagedCLI && snapshot.Category != CategoryDirectCLI {
		return errors.New("writer category is not closeable")
	}
	if snapshot.Identity.PID <= 0 || snapshot.Identity.StartTime == 0 || snapshot.Executable == "" || len(snapshot.Command) == 0 || len(snapshot.ThreadIDs) == 0 {
		return errors.New("writer impact snapshot is incomplete")
	}
	return nil
}

func equalImpactSnapshot(left, right ImpactSnapshot) bool {
	return left.Category == right.Category && left.Identity == right.Identity &&
		left.Executable == right.Executable && slices.Equal(left.Command, right.Command) && slices.Equal(left.ThreadIDs, right.ThreadIDs)
}

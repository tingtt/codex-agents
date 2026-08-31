//go:build darwin || linux

package process

import (
	"context"
	"errors"
	"syscall"
	"testing"
)

func TestControllerSignalsOnlyAfterCompleteRevalidation(t *testing.T) {
	expected := fixtureImpactSnapshot()
	for _, test := range []struct {
		name   string
		mutate func(*ImpactSnapshot)
	}{
		{name: "category", mutate: func(value *ImpactSnapshot) { value.Category = "sharedAppServer" }},
		{name: "pid", mutate: func(value *ImpactSnapshot) { value.Identity.PID++ }},
		{name: "start time", mutate: func(value *ImpactSnapshot) { value.Identity.StartTime++ }},
		{name: "uid", mutate: func(value *ImpactSnapshot) { value.Identity.UID++ }},
		{name: "executable", mutate: func(value *ImpactSnapshot) { value.Executable += "-changed" }},
		{name: "command", mutate: func(value *ImpactSnapshot) { value.Command = append(value.Command, "changed") }},
		{name: "impact", mutate: func(value *ImpactSnapshot) {
			value.ThreadIDs = append(value.ThreadIDs, "223e4567-e89b-12d3-a456-426614174000")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			actual := expected
			actual.Command = append([]string(nil), expected.Command...)
			actual.ThreadIDs = append([]string(nil), expected.ThreadIDs...)
			test.mutate(&actual)
			signals := 0
			controller := fixtureController(actual, &signals)
			if err := controller.RevalidateAndSignal(context.Background(), expected, syscall.SIGTERM); err == nil || signals != 0 {
				t.Fatalf("error=%v signals=%d", err, signals)
			}
		})
	}
	signals := 0
	controller := fixtureController(expected, &signals)
	if err := controller.RevalidateAndSignal(context.Background(), expected, syscall.SIGTERM); err != nil || signals != 1 {
		t.Fatalf("valid revalidation error=%v signals=%d", err, signals)
	}
}

func TestControllerRejectsIdentityMismatchAndUnsupportedSignal(t *testing.T) {
	expected := fixtureImpactSnapshot()
	signals := 0
	controller := fixtureController(expected, &signals)
	controller.Match = func(Identity) error { return ErrProcessIdentityMismatch }
	if err := controller.RevalidateAndSignal(context.Background(), expected, syscall.SIGTERM); !errors.Is(err, ErrProcessIdentityMismatch) || signals != 0 {
		t.Fatalf("identity mismatch error=%v signals=%d", err, signals)
	}
	controller.Match = func(Identity) error { return nil }
	if err := controller.RevalidateAndSignal(context.Background(), expected, syscall.SIGUSR1); err == nil || signals != 0 {
		t.Fatalf("unsupported signal error=%v signals=%d", err, signals)
	}
}

func fixtureImpactSnapshot() ImpactSnapshot {
	return ImpactSnapshot{
		Category:   CategoryDirectCLI,
		Identity:   Identity{PID: 123, StartTime: 456, UID: 501},
		Executable: "/opt/codex", Command: []string{"codex", "resume"},
		ThreadIDs: []string{"123e4567-e89b-12d3-a456-426614174000"},
	}
}

func fixtureController(actual ImpactSnapshot, signals *int) *Controller {
	return &Controller{
		Observe:    func(context.Context, []string) (ImpactSnapshot, error) { return actual, nil },
		Match:      func(Identity) error { return nil },
		Signal:     func(int, syscall.Signal) error { *signals++; return nil },
		CurrentUID: func() uint32 { return 501 },
	}
}

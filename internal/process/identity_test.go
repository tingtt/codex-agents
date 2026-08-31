//go:build darwin || linux

package process

import (
	"errors"
	"os"
	"testing"
)

func TestObserveCurrentProcessAndMatchIdentity(t *testing.T) {
	identity, err := Observe(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if identity.PID != os.Getpid() || identity.StartTime == 0 || identity.UID != uint32(os.Getuid()) {
		t.Fatalf("current identity = %+v", identity)
	}
	if err := Matches(identity); err != nil {
		t.Fatal(err)
	}

	mismatched := identity
	mismatched.StartTime++
	if err := Matches(mismatched); !errors.Is(err, ErrProcessIdentityMismatch) {
		t.Fatalf("Matches() error = %v, want ErrProcessIdentityMismatch", err)
	}
}

package process

import (
	"errors"
	"fmt"
)

var (
	// ErrProcessNotFound indicates that the PID no longer exists.
	ErrProcessNotFound = errors.New("process does not exist")
	// ErrProcessIdentityMismatch indicates PID reuse or a different owner.
	ErrProcessIdentityMismatch = errors.New("process identity mismatch")
)

// Identity combines PID with immutable start-time and owner evidence.
type Identity struct {
	PID       int
	StartTime uint64
	UID       uint32
}

// Matches re-observes a PID and rejects reuse, restart, or owner change.
func Matches(expected Identity) error {
	actual, err := Observe(expected.PID)
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("%w: got %+v, want %+v", ErrProcessIdentityMismatch, actual, expected)
	}
	return nil
}

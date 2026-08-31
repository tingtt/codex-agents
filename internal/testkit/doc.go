// Package testkit provides isolated helpers for contract and end-to-end tests.
// Production packages must not import it.
package testkit

// Helper identifies a test-only executable entry point.
type Helper string

const (
	// FakeAppServer emulates the stable app-server surface.
	FakeAppServer Helper = "fake-app-server"
	// FakeTUI emits deterministic interactive terminal sequences.
	FakeTUI Helper = "fake-tui"
	// LockHolder owns throwaway writer locks for runtime tests.
	LockHolder Helper = "lock-holder"
	// SignalHelper records signals without targeting a real Codex process.
	SignalHelper Helper = "signal-helper"
)

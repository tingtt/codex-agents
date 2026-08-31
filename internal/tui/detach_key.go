package tui

import "time"

// DefaultDetachWindow is the maximum interval between two literal detach keys.
const DefaultDetachWindow = 250 * time.Millisecond

// DetachKey is the default control byte intercepted by an attached client.
const DetachKey byte = 0x1d

// InputActionKind describes how attached-terminal input should be routed.
type InputActionKind uint8

const (
	// ForwardInput sends the action byte to the child PTY.
	ForwardInput InputActionKind = iota
	// DetachSession requests detach without forwarding the control byte.
	DetachSession
)

// InputAction is an output from DetachKeyFilter.
type InputAction struct {
	Kind InputActionKind
	Byte byte
}

// DetachKeyFilter distinguishes a single detach key from a quick double press.
// The caller schedules Flush for Deadline when Pending returns true.
type DetachKeyFilter struct {
	window   time.Duration
	pending  bool
	deadline time.Time
}

// NewDetachKeyFilter creates a filter with the requested double-press window.
func NewDetachKeyFilter(window time.Duration) *DetachKeyFilter {
	if window <= 0 {
		window = DefaultDetachWindow
	}
	return &DetachKeyFilter{window: window}
}

// Push consumes one byte at now and returns immediate routing actions.
func (f *DetachKeyFilter) Push(now time.Time, input byte) []InputAction {
	actions := f.Flush(now)
	if len(actions) > 0 {
		return actions
	}

	if input != DetachKey {
		return []InputAction{{Kind: ForwardInput, Byte: input}}
	}
	if f.pending {
		f.pending = false
		return []InputAction{{Kind: ForwardInput, Byte: DetachKey}}
	}

	f.pending = true
	f.deadline = now.Add(f.window)
	return nil
}

// Flush emits a detach action when the pending single-press window expires.
func (f *DetachKeyFilter) Flush(now time.Time) []InputAction {
	if !f.pending || now.Before(f.deadline) {
		return nil
	}
	f.pending = false
	return []InputAction{{Kind: DetachSession}}
}

// Pending reports whether a single detach key is awaiting its deadline.
func (f *DetachKeyFilter) Pending() bool {
	return f.pending
}

// Deadline returns the current pending deadline. It is zero when not pending.
func (f *DetachKeyFilter) Deadline() time.Time {
	if !f.pending {
		return time.Time{}
	}
	return f.deadline
}

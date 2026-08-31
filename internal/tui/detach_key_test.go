package tui

import (
	"testing"
	"time"
)

func TestSingleDetachKeyIsNotForwarded(t *testing.T) {
	filter := NewDetachKeyFilter(DefaultDetachWindow)
	now := time.Unix(0, 0)
	if actions := filter.Push(now, DetachKey); len(actions) != 0 {
		t.Fatalf("initial actions = %#v, want none", actions)
	}
	if actions := filter.Flush(now.Add(DefaultDetachWindow - time.Millisecond)); len(actions) != 0 {
		t.Fatalf("early flush actions = %#v, want none", actions)
	}
	actions := filter.Flush(now.Add(DefaultDetachWindow))
	if len(actions) != 1 || actions[0].Kind != DetachSession {
		t.Fatalf("deadline actions = %#v, want one detach", actions)
	}
}

func TestDoubleDetachKeyForwardsOneLiteralByte(t *testing.T) {
	filter := NewDetachKeyFilter(DefaultDetachWindow)
	now := time.Unix(0, 0)
	filter.Push(now, DetachKey)
	actions := filter.Push(now.Add(249*time.Millisecond), DetachKey)
	if len(actions) != 1 || actions[0] != (InputAction{Kind: ForwardInput, Byte: DetachKey}) {
		t.Fatalf("double-press actions = %#v, want one literal byte", actions)
	}
	if filter.Pending() {
		t.Fatal("filter remains pending after double press")
	}
}

func TestOrdinaryInputIsNotDelayed(t *testing.T) {
	filter := NewDetachKeyFilter(DefaultDetachWindow)
	actions := filter.Push(time.Unix(0, 0), 'a')
	if len(actions) != 1 || actions[0] != (InputAction{Kind: ForwardInput, Byte: 'a'}) {
		t.Fatalf("ordinary input actions = %#v, want immediate forward", actions)
	}
}

func TestExpiredDetachWinsBeforeLaterInput(t *testing.T) {
	filter := NewDetachKeyFilter(DefaultDetachWindow)
	now := time.Unix(0, 0)
	filter.Push(now, DetachKey)
	actions := filter.Push(now.Add(DefaultDetachWindow+time.Millisecond), 'a')
	if len(actions) != 1 || actions[0].Kind != DetachSession {
		t.Fatalf("expired actions = %#v, want detach", actions)
	}
}

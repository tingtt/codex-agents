//go:build manual

package main

import (
	"slices"
	"testing"

	creackpty "github.com/creack/pty"
)

func TestEnvironmentDisablesCodexKeyboardEnhancement(t *testing.T) {
	environment := environmentWith(
		[]string{"PATH=/bin", disableKeyboardEnhancement + "=0"},
		disableKeyboardEnhancement,
		"1",
	)

	if slices.Contains(environment, disableKeyboardEnhancement+"=0") {
		t.Fatalf("environment retains conflicting value: %#v", environment)
	}
	if !slices.Contains(environment, disableKeyboardEnhancement+"=1") {
		t.Fatalf("environment does not disable keyboard enhancement: %#v", environment)
	}
}

func TestUsableTerminalSizeReplacesZeroDimensions(t *testing.T) {
	size := usableTerminalSize(&creackpty.Winsize{})
	if size.Rows != defaultTerminalRows || size.Cols != defaultTerminalColumns {
		t.Fatalf("terminal size = %dx%d, want %dx%d", size.Cols, size.Rows, defaultTerminalColumns, defaultTerminalRows)
	}
}

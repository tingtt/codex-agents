package pty

import (
	"strings"
	"testing"
)

func TestTerminalSnapshotPreservesAlternateScreenAndAttributes(t *testing.T) {
	terminal := newTerminal(Size{Rows: 4, Columns: 20})
	feedTerminal(t, terminal, "primary")
	feedTerminal(t, terminal, "\x1b[?1049h")
	feedTerminal(t, terminal, "\x1b]0;codex-agents\a")
	feedTerminal(t, terminal, "\x1b[2;3H\x1b[38;2;12;34;56;48;2;65;43;21;1m界")

	snapshot := terminal.snapshot(7)
	if snapshot.Sequence != 7 {
		t.Fatalf("sequence = %d, want 7", snapshot.Sequence)
	}
	if snapshot.Title != "codex-agents" {
		t.Fatalf("title = %q, want codex-agents", snapshot.Title)
	}
	cell := snapshot.Cells[1][2]
	if cell.Text != "界" {
		t.Fatalf("cell text = %q, want 界", cell.Text)
	}
	if !cell.Style.Bold {
		t.Fatal("cell is not bold")
	}
	if cell.Style.Foreground.Mode != ColorTrueColor || cell.Style.Foreground.Name != "0c2238" {
		t.Fatalf("foreground = %#v, want true color 0c2238", cell.Style.Foreground)
	}
	if cell.Style.Background.Mode != ColorTrueColor || cell.Style.Background.Name != "412b15" {
		t.Fatalf("background = %#v, want true color 412b15", cell.Style.Background)
	}

	feedTerminal(t, terminal, "\x1b[?1049l")
	primary := terminal.snapshot(8)
	if !strings.HasPrefix(primary.Display()[0], "primary") {
		t.Fatalf("primary screen was not restored: %q", primary.Display()[0])
	}
}

func TestTerminalFeedPreservesSplitUTF8Rune(t *testing.T) {
	terminal := newTerminal(Size{Rows: 2, Columns: 10})
	encoded := []byte("界")
	if err := terminal.feed(encoded[:1]); err != nil {
		t.Fatalf("feed first byte: %v", err)
	}
	if err := terminal.feed(encoded[1:]); err != nil {
		t.Fatalf("feed remaining bytes: %v", err)
	}
	if got := terminal.snapshot(1).Cells[0][0].Text; got != "界" {
		t.Fatalf("cell text = %q, want 界", got)
	}
}

func TestTerminalResizeChangesSnapshotDimensions(t *testing.T) {
	terminal := newTerminal(Size{Rows: 24, Columns: 80})
	feedTerminal(t, terminal, "\x1b[24;80HX")
	terminal.resize(Size{Rows: 40, Columns: 120})

	snapshot := terminal.snapshot(1)
	if snapshot.Rows != 40 || snapshot.Columns != 120 {
		t.Fatalf("snapshot size = %dx%d, want 120x40", snapshot.Columns, snapshot.Rows)
	}
}

func TestTerminalScrollbackIsBounded(t *testing.T) {
	terminal := newTerminal(Size{Rows: 4, Columns: 20})
	var output strings.Builder
	for line := 0; line < maxScrollbackLines+100; line++ {
		output.WriteString("line\r\n")
	}
	feedTerminal(t, terminal, output.String())

	snapshot := terminal.snapshot(1)
	if len(snapshot.Scrollback) != maxScrollbackLines {
		t.Fatalf("scrollback lines = %d, want %d", len(snapshot.Scrollback), maxScrollbackLines)
	}
}

func TestANSISnapshotRestoresScreenCursorTitleAndColor(t *testing.T) {
	source := newTerminal(Size{Rows: 4, Columns: 20})
	feedTerminal(t, source, "\x1b[?1049h\x1b]0;snapshot-title\a")
	feedTerminal(t, source, "\x1b[2;3H\x1b[38;2;12;34;56;48;5;25;1m界Z")
	feedTerminal(t, source, "\x1b[4;10H\x1b[?25l")
	want := source.snapshot(12)

	restoredTerminal := newTerminal(Size{Rows: 4, Columns: 20})
	if err := restoredTerminal.feed(want.ANSI()); err != nil {
		t.Fatalf("feed ANSI snapshot: %v", err)
	}
	got := restoredTerminal.snapshot(want.Sequence)

	if strings.Join(got.Display(), "\n") != strings.Join(want.Display(), "\n") {
		t.Fatalf("restored display differs\ngot:  %q\nwant: %q", got.Display(), want.Display())
	}
	if got.Title != want.Title {
		t.Fatalf("restored title = %q, want %q", got.Title, want.Title)
	}
	if got.Cursor.Row != want.Cursor.Row || got.Cursor.Column != want.Cursor.Column || got.Cursor.Hidden != want.Cursor.Hidden {
		t.Fatalf("restored cursor = %#v, want %#v", got.Cursor, want.Cursor)
	}
	if got.Cells[1][2].Style != want.Cells[1][2].Style {
		t.Fatalf("restored style = %#v, want %#v", got.Cells[1][2].Style, want.Cells[1][2].Style)
	}
}

func feedTerminal(t *testing.T, terminal *terminal, input string) {
	t.Helper()
	if err := terminal.feed([]byte(input)); err != nil {
		t.Fatalf("feed terminal: %v", err)
	}
}

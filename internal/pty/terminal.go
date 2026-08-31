package pty

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rcarmo/go-te/pkg/te"
)

// ColorMode identifies how a terminal color is encoded.
type ColorMode uint8

const (
	ColorDefault ColorMode = iota
	ColorANSI16
	ColorANSI256
	ColorTrueColor
)

// Color is a terminal cell foreground or background color.
type Color struct {
	Mode  ColorMode
	Index uint8
	Name  string
}

// Style records the visual attributes of a terminal cell.
type Style struct {
	Foreground    Color
	Background    Color
	Bold          bool
	Italics       bool
	Underline     bool
	Strikethrough bool
	Reverse       bool
	Blink         bool
	Conceal       bool
}

// Cell is one position in a terminal screen snapshot.
type Cell struct {
	Text  string
	Style Style
}

// Cursor is the cursor state in a terminal screen snapshot.
type Cursor struct {
	Row    int
	Column int
	Hidden bool
	Style  Style
}

// Snapshot is a complete, immutable terminal screen at a sequence number.
type Snapshot struct {
	Sequence   uint64
	Rows       int
	Columns    int
	Scrollback [][]Cell
	Cells      [][]Cell
	Cursor     Cursor
	Title      string
}

// Display returns the snapshot as display-only text lines.
func (s Snapshot) Display() []string {
	lines := make([]string, len(s.Cells))
	for row, cells := range s.Cells {
		for _, cell := range cells {
			lines[row] += cell.Text
		}
	}
	return lines
}

// ANSI renders a self-contained alternate-screen snapshot. Applying deltas
// with sequence numbers greater than Sequence continues from this state.
func (s Snapshot) ANSI() []byte {
	var output strings.Builder
	output.WriteString("\x1b[?1049h\x1b[2J\x1b[H")
	if title := sanitizeTitle(s.Title); title != "" {
		fmt.Fprintf(&output, "\x1b]0;%s\a", title)
	}

	var current Style
	styleSet := false
	for row, cells := range s.Cells {
		fmt.Fprintf(&output, "\x1b[%d;1H", row+1)
		for _, cell := range cells {
			if cell.Text == "" {
				continue
			}
			if !styleSet || cell.Style != current {
				output.WriteString(styleSequence(cell.Style))
				current = cell.Style
				styleSet = true
			}
			output.WriteString(cell.Text)
		}
	}
	output.WriteString("\x1b[0m")
	if s.Cursor.Hidden {
		output.WriteString("\x1b[?25l")
	} else {
		output.WriteString("\x1b[?25h")
	}
	fmt.Fprintf(&output, "\x1b[%d;%dH", s.Cursor.Row+1, s.Cursor.Column+1)
	output.WriteString(styleSequence(s.Cursor.Style))
	return []byte(output.String())
}

func styleSequence(style Style) string {
	parameters := []string{"0"}
	if style.Bold {
		parameters = append(parameters, "1")
	}
	if style.Italics {
		parameters = append(parameters, "3")
	}
	if style.Underline {
		parameters = append(parameters, "4")
	}
	if style.Blink {
		parameters = append(parameters, "5")
	}
	if style.Reverse {
		parameters = append(parameters, "7")
	}
	if style.Conceal {
		parameters = append(parameters, "8")
	}
	if style.Strikethrough {
		parameters = append(parameters, "9")
	}
	parameters = append(parameters, colorParameters(style.Foreground, true)...)
	parameters = append(parameters, colorParameters(style.Background, false)...)
	return "\x1b[" + strings.Join(parameters, ";") + "m"
}

func colorParameters(color Color, foreground bool) []string {
	defaultCode := "49"
	baseCode := 40
	brightCode := 100
	extendedCode := "48"
	if foreground {
		defaultCode = "39"
		baseCode = 30
		brightCode = 90
		extendedCode = "38"
	}

	switch color.Mode {
	case ColorANSI16:
		if color.Index < 8 {
			return []string{strconv.Itoa(baseCode + int(color.Index))}
		}
		return []string{strconv.Itoa(brightCode + int(color.Index-8))}
	case ColorANSI256:
		return []string{extendedCode, "5", strconv.Itoa(int(color.Index))}
	case ColorTrueColor:
		red, green, blue, ok := parseHexColor(color.Name)
		if !ok {
			return []string{defaultCode}
		}
		return []string{extendedCode, "2", strconv.Itoa(red), strconv.Itoa(green), strconv.Itoa(blue)}
	default:
		return []string{defaultCode}
	}
}

func parseHexColor(value string) (int, int, int, bool) {
	if len(value) != 6 {
		return 0, 0, 0, false
	}
	decoded, err := strconv.ParseUint(value, 16, 24)
	if err != nil {
		return 0, 0, 0, false
	}
	return int(decoded >> 16), int(decoded >> 8 & 0xff), int(decoded & 0xff), true
}

func sanitizeTitle(title string) string {
	return strings.Map(func(character rune) rune {
		if character < 0x20 || character == 0x7f {
			return -1
		}
		return character
	}, title)
}

type terminal struct {
	screen  *te.HistoryScreen
	stream  *te.Stream
	pending []byte
}

func newTerminal(size Size) *terminal {
	screen := te.NewHistoryScreen(int(size.Columns), int(size.Rows), maxScrollbackLines)
	return &terminal{
		screen: screen,
		stream: te.NewStream(screen, false),
	}
}

func (t *terminal) feed(data []byte) error {
	data = append(t.pending, data...)
	complete := 0
	for complete < len(data) {
		remaining := data[complete:]
		if !utf8.FullRune(remaining) {
			break
		}
		_, width := utf8.DecodeRune(remaining)
		complete += width
	}

	if complete == 0 {
		t.pending = append(t.pending[:0], data...)
		return nil
	}
	if err := t.stream.Feed(string(data[:complete])); err != nil {
		return err
	}
	t.pending = append(t.pending[:0], data[complete:]...)
	return nil
}

func (t *terminal) resize(size Size) {
	t.screen.Resize(int(size.Rows), int(size.Columns))
}

func (t *terminal) snapshot(sequence uint64) Snapshot {
	cells := convertCells(t.screen.Buffer)
	scrollback := convertCells(t.screen.History())

	return Snapshot{
		Sequence:   sequence,
		Rows:       t.screen.Lines,
		Columns:    t.screen.Columns,
		Scrollback: scrollback,
		Cells:      cells,
		Cursor: Cursor{
			Row:    t.screen.Cursor.Row,
			Column: t.screen.Cursor.Col,
			Hidden: t.screen.Cursor.Hidden,
			Style:  convertStyle(t.screen.Cursor.Attr),
		},
		Title: t.screen.Title,
	}
}

const maxScrollbackLines = 2000

func convertCells(source [][]te.Cell) [][]Cell {
	cells := make([][]Cell, len(source))
	for row, sourceRow := range source {
		cells[row] = make([]Cell, len(sourceRow))
		for column, cell := range sourceRow {
			cells[row][column] = Cell{
				Text:  cell.Data,
				Style: convertStyle(cell.Attr),
			}
		}
	}
	return cells
}

func convertStyle(attr te.Attr) Style {
	return Style{
		Foreground:    convertColor(attr.Fg),
		Background:    convertColor(attr.Bg),
		Bold:          attr.Bold,
		Italics:       attr.Italics,
		Underline:     attr.Underline,
		Strikethrough: attr.Strikethrough,
		Reverse:       attr.Reverse,
		Blink:         attr.Blink,
		Conceal:       attr.Conceal,
	}
}

func convertColor(color te.Color) Color {
	return Color{
		Mode:  ColorMode(color.Mode),
		Index: color.Index,
		Name:  color.Name,
	}
}

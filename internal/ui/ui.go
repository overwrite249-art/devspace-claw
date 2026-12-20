// Package ui prints what people read in a terminal: titles, aligned settings,
// check results, boxes and tables.
//
// Every command used to format its own output, so each one looked different and
// none of them used colour. The rules here are small and the same everywhere:
//
//   - Colour and symbols appear only when the writer is a terminal, NO_COLOR is
//     not set and TERM is not dumb (FORCE_COLOR turns colour on regardless).
//     Piped output, files and tests get plain ASCII, so scripts and logs stay
//     stable.
//   - Symbols are ASCII on the Windows console unless Windows Terminal is
//     detected, because the legacy console garbles UTF-8.
//   - Nothing here decides what to say, only how it looks.
package ui

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mattn/go-colorable"
	"github.com/mattn/go-isatty"
)

// ANSI styles. Kept to the 8 basic colours so any terminal theme reads them.
const (
	reset  = "\x1b[0m"
	bold   = "\x1b[1m"
	dim    = "\x1b[2m"
	red    = "\x1b[31m"
	green  = "\x1b[32m"
	yellow = "\x1b[33m"
	cyan   = "\x1b[36m"
)

// Printer writes styled text to one writer.
type Printer struct {
	w       io.Writer
	color   bool
	unicode bool
}

// New returns a Printer for w, styled when w is an interactive terminal.
func New(w io.Writer) *Printer {
	terminal := false
	if file, ok := w.(*os.File); ok {
		fd := file.Fd()
		terminal = isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
	}
	return newFor(w, terminal, runtime.GOOS, os.Getenv)
}

// newFor decides the style for w. Colour is for a terminal, or for anyone who
// sets FORCE_COLOR, and NO_COLOR turns it off and nothing else: the symbols
// and frames stay on a terminal (no-color.org). TERM=dumb gets plain ASCII.
func newFor(w io.Writer, terminal bool, goos string, getenv func(string) string) *Printer {
	dumb := getenv("TERM") == "dumb"
	force := getenv("FORCE_COLOR") != ""
	color := getenv("NO_COLOR") == "" && (force || (terminal && !dumb))
	unicode := (force || (terminal && !dumb)) && unicodeFor(goos, getenv)
	if file, ok := w.(*os.File); ok && color {
		w = colorable.NewColorable(file)
	}
	return &Printer{w: w, color: color, unicode: unicode}
}

// Styled returns a Printer that always uses colour, and symbols when unicode is
// true. It exists for tests and for callers that know better than detection.
func Styled(w io.Writer, unicode bool) *Printer {
	return &Printer{w: w, color: true, unicode: unicode}
}

// unicodeFor reports whether a terminal shows the symbols. On Windows the old
// console garbles UTF-8, but Windows Terminal, VS Code's terminal, ConEmu and
// mintty (Git Bash, which sets TERM) show it.
func unicodeFor(goos string, getenv func(string) string) bool {
	if goos != "windows" {
		return true
	}
	return getenv("WT_SESSION") != "" || getenv("TERM_PROGRAM") == "vscode" ||
		strings.EqualFold(getenv("ConEmuANSI"), "ON") || getenv("TERM") != ""
}

// Colored reports whether styling is on.
func (p *Printer) Colored() bool { return p.color }

func (p *Printer) style(code, text string) string {
	if !p.color || text == "" {
		return text
	}
	return code + text + reset
}

// Bold, Dim, Accent, Good, Warning and Bad style inline text. They return the
// text unchanged when styling is off.
func (p *Printer) Bold(text string) string    { return p.style(bold, text) }
func (p *Printer) Dim(text string) string     { return p.style(dim, text) }
func (p *Printer) Accent(text string) string  { return p.style(cyan, text) }
func (p *Printer) Good(text string) string    { return p.style(green, text) }
func (p *Printer) Warning(text string) string { return p.style(yellow, text) }
func (p *Printer) Bad(text string) string     { return p.style(red, text) }

func (p *Printer) write(format string, args ...any) {
	_, _ = fmt.Fprintf(p.w, format, args...)
}

// Blank prints an empty line.
func (p *Printer) Blank() { p.write("\n") }

// Line prints text as it is.
func (p *Printer) Line(format string, args ...any) {
	p.write(format+"\n", args...)
}

// Title prints the name of the program with a detail (usually the version) and
// a rule under it.
func (p *Printer) Title(name, detail string) {
	text := p.Bold(name)
	width := utf8.RuneCountInString(name)
	if detail != "" {
		text += "  " + p.Dim(detail)
		width += 2 + utf8.RuneCountInString(detail)
	}
	p.write("\n%s\n%s\n", text, p.Dim(strings.Repeat(p.pick("\u2500", "-"), max(width, 24))))
}

// Section prints a heading that starts a group.
func (p *Printer) Section(name string) {
	p.write("\n%s\n", p.style(bold+cyan, name))
}

// Row is one label and value.
type Row struct {
	Label string
	Value string
}

// Rows prints rows with the values lined up. An empty label continues the row
// above it.
func (p *Printer) Rows(rows ...Row) { p.rows(p.Dim, rows) }

// Commands is Rows for things to type: the labels stand out instead of fading.
func (p *Printer) Commands(rows ...Row) { p.rows(p.Accent, rows) }

func (p *Printer) rows(label func(string) string, rows []Row) {
	width := 0
	for _, row := range rows {
		width = max(width, utf8.RuneCountInString(row.Label))
	}
	// A long value wraps under itself, not back to the edge. Labels too long
	// to leave a value room (a command with its arguments, say) put each
	// value on the line below, indented.
	if lineWidth()-width-4 < 20 {
		for _, row := range rows {
			if row.Label != "" {
				p.write("  %s\n", label(row.Label))
			}
			for _, line := range wrap(row.Value, lineWidth()-6) {
				p.write("      %s\n", line)
			}
		}
		return
	}
	under := strings.Repeat(" ", width+4)
	for _, row := range rows {
		pad := strings.Repeat(" ", width-utf8.RuneCountInString(row.Label))
		for i, line := range wrap(row.Value, lineWidth()-width-4) {
			if i == 0 {
				p.write("  %s%s  %s\n", label(row.Label), pad, line)
			} else {
				p.write("%s%s\n", under, line)
			}
		}
	}
}

// OK, Warn, Fail, Note and Step print one status line each.
func (p *Printer) OK(format string, args ...any) {
	p.status(p.Good(p.pick("\u2714", "ok")), format, args...)
}

func (p *Printer) Warn(format string, args ...any) {
	p.status(p.Warning(p.pick("\u25B2", "!!")), format, args...)
}

func (p *Printer) Fail(format string, args ...any) {
	p.status(p.Bad(p.pick("\u2716", "xx")), format, args...)
}

func (p *Printer) Note(format string, args ...any) {
	p.status(p.Accent(p.pick("\u2022", "*")), format, args...)
}

func (p *Printer) Step(format string, args ...any) {
	p.status(p.Accent(p.pick("\u203A", ">")), format, args...)
}

// status keeps the symbol column two characters wide in both styles; a long
// text wraps under itself.
func (p *Printer) status(symbol, format string, args ...any) {
	for i, line := range wrap(fmt.Sprintf(format, args...), lineWidth()-6) {
		if i == 0 {
			p.write("  %s  %s\n", symbol, line)
		} else {
			p.write("      %s\n", line)
		}
	}
}

// Detail prints a continuation line under a status line, wrapped.
func (p *Printer) Detail(format string, args ...any) {
	for _, line := range wrap(fmt.Sprintf(format, args...), lineWidth()-6) {
		p.write("      %s\n", p.Dim(line))
	}
}

// Para prints a paragraph of prose, wrapped, two spaces in.
func (p *Printer) Para(format string, args ...any) {
	for _, line := range wrap(fmt.Sprintf(format, args...), lineWidth()-2) {
		p.write("  %s\n", line)
	}
}

// Command prints something to type.
func (p *Printer) Command(format string, args ...any) {
	p.write("      %s %s\n", p.Dim("$"), p.Accent(fmt.Sprintf(format, args...)))
}

// Table prints columns lined up under a header. Cells are never cut: a table
// that hides a path is worse than a wide one.
func (p *Printer) Table(header []string, rows [][]string) {
	widths := make([]int, len(header))
	for i, h := range header {
		widths[i] = utf8.RuneCountInString(h)
	}
	for _, row := range rows {
		for i, cell := range row {
			if i < len(widths) {
				widths[i] = max(widths[i], utf8.RuneCountInString(cell))
			}
		}
	}
	line := func(cells []string, style func(string) string) {
		var b strings.Builder
		b.WriteString(" ")
		for i, width := range widths {
			cell := ""
			if i < len(cells) {
				cell = cells[i]
			}
			pad := strings.Repeat(" ", width-utf8.RuneCountInString(cell))
			b.WriteString(" " + style(cell) + pad + " ")
		}
		p.write("%s\n", strings.TrimRight(b.String(), " "))
	}
	line(header, p.Bold)
	for _, row := range rows {
		line(row, func(s string) string { return s })
	}
}

// Box prints lines inside a frame. An empty line stays empty inside it.
func (p *Printer) Box(lines ...string) { p.BoxMin(0, lines...) }

// BoxMin is Box with a minimum inner width, so a short line does not produce a
// cramped frame.
func (p *Printer) BoxMin(minWidth int, lines ...string) {
	width := minWidth
	for _, line := range lines {
		width = max(width, utf8.RuneCountInString(line))
	}
	tl, tr, bl, br, h, v := p.pick("\u256D", "+"), p.pick("\u256E", "+"), p.pick("\u2570", "+"), p.pick("\u256F", "+"), p.pick("\u2500", "-"), p.pick("\u2502", "|")
	p.write("%s\n", p.Accent(tl+strings.Repeat(h, width+4)+tr))
	for _, line := range lines {
		pad := strings.Repeat(" ", width-utf8.RuneCountInString(line))
		p.write("%s  %s%s  %s\n", p.Accent(v), line, pad, p.Accent(v))
	}
	p.write("%s\n", p.Accent(bl+strings.Repeat(h, width+4)+br))
}

// Printable returns text from outside, a chat message say, as it can be
// printed on a terminal. An escape sequence in it would run there: clear the
// screen, retitle the window, write the clipboard (OSC 52), hide or overwrite
// lines. Each control character is shown as its picture instead (ESC as ␛),
// a C1 control or a byte that is not UTF-8 as U+FFFD; line breaks and tabs
// stay, and a CR LF is a line break.
func Printable(s string) string {
	if !strings.ContainsFunc(s, unprintable) {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r < 0x20:
			return 0x2400 + r // ␀ to ␟
		case r == 0x7f:
			return 0x2421 // ␡
		case r >= 0x80 && r <= 0x9f, unicode.Is(unicode.Bidi_Control, r):
			// A bidi control can reorder what follows it, so one line could
			// read as another.
			return utf8.RuneError
		}
		return r
	}, s)
}

func unprintable(r rune) bool {
	return (r < 0x20 && r != '\n' && r != '\t') || (r >= 0x7f && r <= 0x9f) || r == utf8.RuneError || unicode.Is(unicode.Bidi_Control, r)
}

// lineWidth is how many columns a line may take: COLUMNS when the shell
// exports it, 80 otherwise. Rows, details and paragraphs wrap to it at
// spaces; a word longer than a line, a path say, is never cut, and a command
// to type is never wrapped.
func lineWidth() int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("COLUMNS"))); err == nil && n >= 40 {
		return n
	}
	return 80
}

var styleCode = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripStyle(s string) string { return styleCode.ReplaceAllString(s, "") }

// visibleWidth is how many columns s takes on a terminal: styles take none.
func visibleWidth(s string) int { return utf8.RuneCountInString(stripStyle(s)) }

// wrap breaks text into lines of at most room columns, at spaces; its own
// line breaks stay. A room under 20 columns is not worth wrapping into.
func wrap(text string, room int) []string {
	var lines []string
	for _, paragraph := range strings.Split(text, "\n") {
		if room < 20 || visibleWidth(paragraph) <= room {
			lines = append(lines, paragraph)
			continue
		}
		var line strings.Builder
		used := 0
		for _, word := range strings.Split(paragraph, " ") {
			w := visibleWidth(word)
			switch {
			case line.Len() == 0:
				line.WriteString(word)
				used = w
			case used+1+w <= room:
				line.WriteString(" " + word)
				used += 1 + w
			default:
				lines = append(lines, line.String())
				line.Reset()
				line.WriteString(word)
				used = w
			}
		}
		lines = append(lines, line.String())
	}
	return lines
}

func (p *Printer) pick(fancy, plain string) string {
	if p.unicode {
		return fancy
	}
	return plain
}

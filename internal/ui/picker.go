package ui

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

// PickItem is one row of a multi-select list.
type PickItem struct {
	Label  string
	Tag    string // short status shown after the label, such as "installed"
	Detail string
}

// ErrCancelled is returned when the user leaves a picker without choosing.
var ErrCancelled = errors.New("cancelled")

type keyKind int

const (
	keyRune keyKind = iota
	keyUp
	keyDown
	keyPageUp
	keyPageDown
	keySpace
	keyEnter
	keyBackspace
	keyCancel
	keySelectAll
)

type key struct {
	kind keyKind
	r    rune
}

// parseKeys turns bytes read from a raw terminal into keys.
func parseKeys(b []byte) []key {
	var keys []key
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c == 0x1b && i+2 < len(b) && (b[i+1] == '[' || b[i+1] == 'O'):
			// An escape sequence: ESC [ <params> <final byte>.
			j := i + 2
			for j < len(b) && (b[j] < '@' || b[j] > '~') {
				j++
			}
			if j < len(b) {
				switch seq := string(b[i+2 : j+1]); seq {
				case "A":
					keys = append(keys, key{kind: keyUp})
				case "B":
					keys = append(keys, key{kind: keyDown})
				case "5~":
					keys = append(keys, key{kind: keyPageUp})
				case "6~":
					keys = append(keys, key{kind: keyPageDown})
				}
			}
			i = j + 1
		case c == 0x1b, c == 0x03: // a lone Escape, or Ctrl+C
			keys = append(keys, key{kind: keyCancel})
			i++
		case c == '\r' || c == '\n':
			keys = append(keys, key{kind: keyEnter})
			i++
		case c == ' ':
			keys = append(keys, key{kind: keySpace})
			i++
		case c == 0x7f || c == 0x08:
			keys = append(keys, key{kind: keyBackspace})
			i++
		case c == 0x01: // Ctrl+A
			keys = append(keys, key{kind: keySelectAll})
			i++
		case c < 0x20:
			i++
		default:
			r, size := utf8.DecodeRune(b[i:])
			keys = append(keys, key{kind: keyRune, r: r})
			i += size
		}
	}
	return keys
}

// picker is the list's state, kept apart from the terminal so it can be
// tested.
type picker struct {
	title    string
	items    []PickItem
	selected []bool
	filter   string
	visible  []int // indexes into items that match the filter
	cursor   int   // position in visible
	top      int   // first visible row shown
	rows     int   // list rows that fit on screen
}

func newPicker(title string, items []PickItem, rows int) *picker {
	p := &picker{title: title, items: items, selected: make([]bool, len(items)), rows: max(rows, 3)}
	p.refilter()
	return p
}

func (p *picker) refilter() {
	p.visible = p.visible[:0]
	words := strings.Fields(strings.ToLower(p.filter))
	for i, it := range p.items {
		hay := strings.ToLower(it.Label + " " + it.Detail + " " + it.Tag)
		match := true
		for _, w := range words {
			if !strings.Contains(hay, w) {
				match = false
				break
			}
		}
		if match {
			p.visible = append(p.visible, i)
		}
	}
	p.cursor, p.top = 0, 0
}

func (p *picker) move(delta int) {
	if len(p.visible) == 0 {
		return
	}
	p.cursor = min(max(p.cursor+delta, 0), len(p.visible)-1)
	if p.cursor < p.top {
		p.top = p.cursor
	}
	if p.cursor >= p.top+p.rows {
		p.top = p.cursor - p.rows + 1
	}
}

// press applies one key and reports whether the picker is finished.
func (p *picker) press(k key) (done, cancelled bool) {
	switch k.kind {
	case keyUp:
		p.move(-1)
	case keyDown:
		p.move(1)
	case keyPageUp:
		p.move(-p.rows)
	case keyPageDown:
		p.move(p.rows)
	case keySpace:
		if len(p.visible) > 0 {
			i := p.visible[p.cursor]
			p.selected[i] = !p.selected[i]
			p.move(1)
		}
	case keySelectAll:
		all := true
		for _, i := range p.visible {
			all = all && p.selected[i]
		}
		for _, i := range p.visible {
			p.selected[i] = !all
		}
	case keyBackspace:
		if p.filter != "" {
			_, size := utf8.DecodeLastRuneInString(p.filter)
			p.filter = p.filter[:len(p.filter)-size]
			p.refilter()
		}
	case keyRune:
		p.filter += string(k.r)
		p.refilter()
	case keyEnter:
		return true, false
	case keyCancel:
		// Escape clears a filter first; a second press leaves.
		if p.filter != "" {
			p.filter = ""
			p.refilter()
			return false, false
		}
		return true, true
	}
	return false, false
}

// chosen returns the selected indexes. Pressing Enter with nothing ticked
// takes the highlighted row, so a single pick needs no Space.
func (p *picker) chosen() []int {
	var out []int
	for i, s := range p.selected {
		if s {
			out = append(out, i)
		}
	}
	if len(out) == 0 && len(p.visible) > 0 {
		out = []int{p.visible[p.cursor]}
	}
	return out
}

// view renders the picker as lines no wider than width.
func (p *picker) view(width int) []string {
	count := 0
	for _, s := range p.selected {
		if s {
			count++
		}
	}
	lines := []string{
		Bold(p.title) + Dim(fmt.Sprintf("  %d selected", count)),
		Dim("filter: ") + p.filter + Dim("▏"),
	}
	labelW := 0
	for _, it := range p.items {
		labelW = max(labelW, utf8.RuneCountInString(it.Label))
	}
	end := min(p.top+p.rows, len(p.visible))
	for row := p.top; row < end; row++ {
		i := p.visible[row]
		it := p.items[i]
		pointer, box := "  ", "[ ]"
		if row == p.cursor {
			pointer = Cyan("❯ ")
		}
		if p.selected[i] {
			box = Green("[✓]")
		}
		label := it.Label + strings.Repeat(" ", labelW-utf8.RuneCountInString(it.Label))
		if row == p.cursor {
			label = Bold(label)
		}
		tag := ""
		if it.Tag != "" {
			tag = Green(it.Tag) + "  "
		}
		room := width - 2 - 4 - labelW - 2 - Width(tag) - 1
		lines = append(lines, pointer+box+" "+label+"  "+tag+Dim(Truncate(it.Detail, max(room, 10))))
	}
	if len(p.visible) == 0 {
		lines = append(lines, Dim("  nothing matches"))
	}
	if more := len(p.visible) - end; more > 0 {
		lines = append(lines, Dim(fmt.Sprintf("  … %d more below", more)))
	}
	lines = append(lines, Dim("↑↓ move · space select · type to filter · ctrl+a all · enter confirm · esc cancel"))
	return lines
}

// Pick shows an interactive multi-select list and returns the indexes the
// user chose. It needs a terminal on both stdin and stderr.
func Pick(title string, items []PickItem) ([]int, error) {
	if !Interactive() {
		return nil, errors.New("an interactive terminal is needed to pick from a list")
	}
	fd := int(os.Stdin.Fd())
	width, height := 100, 24
	if w, h, err := term.GetSize(int(os.Stderr.Fd())); err == nil && w > 0 && h > 0 {
		width, height = w, h
	}
	old, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	defer term.Restore(fd, old)

	p := newPicker(title, items, min(height-6, 15))
	drawn := 0
	draw := func() {
		var b strings.Builder
		if drawn > 0 {
			fmt.Fprintf(&b, "\x1b[%dA", drawn)
		}
		b.WriteString("\r\x1b[J")
		lines := p.view(width - 1)
		for _, l := range lines {
			b.WriteString(l + "\r\n")
		}
		drawn = len(lines)
		os.Stderr.WriteString(b.String())
	}
	clear := func() {
		if drawn > 0 {
			fmt.Fprintf(os.Stderr, "\x1b[%dA\r\x1b[J", drawn)
		}
	}
	os.Stderr.WriteString("\x1b[?25l") // hide the cursor while the list is up
	defer os.Stderr.WriteString("\x1b[?25h")

	buf := make([]byte, 64)
	for {
		draw()
		n, err := os.Stdin.Read(buf)
		if err != nil {
			clear()
			return nil, err
		}
		for _, k := range parseKeys(buf[:n]) {
			done, cancelled := p.press(k)
			if cancelled {
				clear()
				return nil, ErrCancelled
			}
			if done {
				clear()
				return p.chosen(), nil
			}
		}
	}
}

package ui

import (
	"strings"
	"testing"
)

func items() []PickItem {
	return []PickItem{
		{Label: "sherlock", Detail: "usernames across social networks"},
		{Label: "maigret", Detail: "username dossier"},
		{Label: "holehe", Detail: "email registrations", Tag: "installed"},
		{Label: "subfinder", Detail: "subdomains"},
		{Label: "nmap", Detail: "ports"},
	}
}

// feed types a byte sequence into a picker, as a raw terminal would deliver it.
func feed(p *picker, input string) (done, cancelled bool) {
	for _, k := range parseKeys([]byte(input)) {
		if done, cancelled = p.press(k); done {
			return
		}
	}
	return
}

const (
	up, down = "\x1b[A", "\x1b[B"
	esc      = "\x1b"
)

func TestPickerSelectsWithSpace(t *testing.T) {
	p := newPicker("Install", items(), 10)
	done, cancelled := feed(p, " "+down+" \r") // tick sherlock, skip maigret, tick holehe
	if !done || cancelled {
		t.Fatalf("done=%v cancelled=%v", done, cancelled)
	}
	if got := p.chosen(); len(got) != 2 || got[0] != 0 || got[1] != 2 {
		t.Errorf("chosen = %v; want [0 2]", got)
	}
}

func TestPickerEnterTakesHighlightedRow(t *testing.T) {
	p := newPicker("Install", items(), 10)
	feed(p, down+down+up+"\r")
	if got := p.chosen(); len(got) != 1 || got[0] != 1 {
		t.Errorf("chosen = %v; want the highlighted row [1]", got)
	}
}

func TestPickerFilter(t *testing.T) {
	p := newPicker("Install", items(), 10)
	feed(p, "user")
	if len(p.visible) != 2 {
		t.Fatalf("filter 'user' shows %d rows; want sherlock and maigret", len(p.visible))
	}
	feed(p, "\x01") // ctrl+a ticks only what is shown
	feed(p, "\x7f\x7f\x7f\x7f")
	if len(p.visible) != 5 {
		t.Fatalf("clearing the filter shows %d rows; want 5", len(p.visible))
	}
	if got := p.chosen(); len(got) != 2 || got[0] != 0 || got[1] != 1 {
		t.Errorf("chosen = %v; want [0 1]", got)
	}
	// The tag is searchable too.
	feed(p, "installed")
	if len(p.visible) != 1 || p.items[p.visible[0]].Label != "holehe" {
		t.Errorf("filter 'installed' = %v", p.visible)
	}
}

func TestPickerEscapeClearsFilterThenCancels(t *testing.T) {
	p := newPicker("Install", items(), 10)
	feed(p, "zzz")
	if done, _ := feed(p, esc); done || p.filter != "" {
		t.Fatalf("first Escape should only clear the filter (done=%v filter=%q)", done, p.filter)
	}
	if done, cancelled := feed(p, esc); !done || !cancelled {
		t.Errorf("second Escape should cancel (done=%v cancelled=%v)", done, cancelled)
	}
	p = newPicker("Install", items(), 10)
	if done, cancelled := feed(p, "\x03"); !done || !cancelled {
		t.Error("Ctrl+C should cancel")
	}
}

func TestPickerScrollsAndStaysInBounds(t *testing.T) {
	p := newPicker("Install", items(), 3)
	feed(p, strings.Repeat(down, 20))
	if p.cursor != 4 || p.top != 2 {
		t.Errorf("after scrolling down: cursor=%d top=%d; want 4 and 2", p.cursor, p.top)
	}
	feed(p, strings.Repeat(up, 20))
	if p.cursor != 0 || p.top != 0 {
		t.Errorf("after scrolling up: cursor=%d top=%d; want 0 and 0", p.cursor, p.top)
	}
	// With nothing visible, keys must not panic.
	feed(p, "qqqq"+down+" "+up+"\x01")
	if got := p.chosen(); len(got) != 0 {
		t.Errorf("chosen with nothing visible = %v", got)
	}
}

func TestPickerViewFitsWidth(t *testing.T) {
	p := newPicker("Install", items(), 3)
	lines := p.view(60)
	if len(lines) != 2+3+1+1 { // header, filter, 3 rows, "more below", help
		t.Fatalf("view has %d lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, l := range lines[:len(lines)-1] {
		if Width(l) > 60 {
			t.Errorf("line is %d cells wide, over 60: %q", Width(l), l)
		}
	}
	if !strings.Contains(lines[5], "2 more below") {
		t.Errorf("missing overflow hint: %q", lines[5])
	}
}

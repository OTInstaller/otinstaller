// Package ui holds the small amount of terminal presentation ot needs:
// colour, tables, a download progress line and a yes/no prompt.
package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"
)

var (
	colorOn   bool
	stderrTTY bool
	stdinTTY  bool
)

// Init decides whether to use colour. Colour is off when stdout is not a
// terminal, when NO_COLOR is set, or when the user passed --no-color.
func Init(noColor bool) {
	stdoutTTY := term.IsTerminal(int(os.Stdout.Fd()))
	stderrTTY = term.IsTerminal(int(os.Stderr.Fd()))
	stdinTTY = term.IsTerminal(int(os.Stdin.Fd()))
	colorOn = stdoutTTY && stderrTTY && !noColor && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	if colorOn {
		colorOn = enableVT()
	}
}

// Interactive reports whether ot can ask the user a question.
func Interactive() bool { return stdinTTY && stderrTTY }

// StderrTTY reports whether progress output will be seen live.
func StderrTTY() bool { return stderrTTY }

func wrap(code, s string) string {
	if !colorOn || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func Bold(s string) string   { return wrap("1", s) }
func Dim(s string) string    { return wrap("2", s) }
func Red(s string) string    { return wrap("31", s) }
func Green(s string) string  { return wrap("32", s) }
func Yellow(s string) string { return wrap("33", s) }
func Cyan(s string) string   { return wrap("36", s) }

// Status marks, used as line prefixes.
func OK() string   { return Green("✓") }
func Fail() string { return Red("✗") }
func Warn() string { return Yellow("!") }

var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")

// Width is the number of terminal cells s occupies, ignoring colour codes.
func Width(s string) int { return utf8.RuneCountInString(ansi.ReplaceAllString(s, "")) }

// Truncate shortens plain text to max cells, ending in an ellipsis.
func Truncate(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	r := []rune(s)
	return strings.TrimRight(string(r[:max-1]), " ") + "…"
}

// TermWidth is the stdout width, or 100 when it cannot be determined.
func TermWidth() int {
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 {
		return w
	}
	return 100
}

// Table prints rows under headers in aligned columns. The last column is
// truncated to fit the terminal.
func Table(w io.Writer, headers []string, rows [][]string) {
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = Width(h)
	}
	for _, row := range rows {
		for i, c := range row {
			if i < len(widths) && Width(c) > widths[i] {
				widths[i] = Width(c)
			}
		}
	}
	last := len(headers) - 1
	used := 0
	for i := 0; i < last; i++ {
		used += widths[i] + 2
	}
	room := TermWidth() - used - 1
	if room < 20 {
		room = 20
	}
	line := func(cells []string, style func(string) string) {
		var b strings.Builder
		for i, c := range cells {
			if i == last {
				b.WriteString(style(Truncate(c, room)))
				break
			}
			b.WriteString(style(c))
			b.WriteString(strings.Repeat(" ", widths[i]-Width(c)+2))
		}
		fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	}
	line(headers, Bold)
	for _, row := range rows {
		line(row, func(s string) string { return s })
	}
}

// Progress returns a callback that redraws one download line on stderr. It
// returns nil when stderr is not a terminal, so piped output stays clean.
func Progress() func(label string, done, total int64) {
	if !stderrTTY {
		return nil
	}
	lastPct := int64(-1)
	return func(label string, done, total int64) {
		if total <= 0 {
			return
		}
		pct := done * 100 / total
		if pct == lastPct && done != total {
			return
		}
		lastPct = pct
		const cells = 24
		filled := int(pct * cells / 100)
		bar := strings.Repeat("█", filled) + strings.Repeat("░", cells-filled)
		fmt.Fprintf(os.Stderr, "\r  %s %s %3d%%  %.1f/%.1f MB", Dim(label), Cyan(bar), pct, mb(done), mb(total))
		if done >= total {
			fmt.Fprint(os.Stderr, "\r\x1b[2K")
			lastPct = -1
		}
	}
}

func mb(n int64) float64 { return float64(n) / (1 << 20) }

// Spin animates a one-line "working" indicator on stderr until the returned
// function is called. Off a terminal it does nothing.
func Spin(label string) (stop func()) {
	if !stderrTTY {
		return func() {}
	}
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
		tick := time.NewTicker(90 * time.Millisecond)
		defer tick.Stop()
		start := time.Now()
		for i := 0; ; i++ {
			line := label
			if d := time.Since(start); d >= 2*time.Second {
				line += " · " + d.Round(time.Second).String()
			}
			fmt.Fprintf(os.Stderr, "\r\x1b[2K  %s %s", Cyan(frames[i%len(frames)]), Dim(line))
			select {
			case <-done:
				fmt.Fprint(os.Stderr, "\r\x1b[2K")
				return
			case <-tick.C:
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

// Confirm asks a yes/no question on stderr and reads the answer from stdin.
func Confirm(question string) (bool, error) {
	fmt.Fprintf(os.Stderr, "%s %s ", question, Dim("[y/N]"))
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

// ReadSecret prompts on stderr and reads a line from the terminal without
// echoing it.
func ReadSecret(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

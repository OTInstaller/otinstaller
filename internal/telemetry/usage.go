package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/otinstaller/otinstaller/internal/oserr"
)

/* What the other commands report: which command ran and whether it worked,
   which tools were installed and removed and how, how each tool did in a
   scan, which installed tools no longer start, and where ot itself crashed.

   The rules are the ones `ot mcp` reports under. An event never holds a
   target, an argument, a file name, any output or an error message; every
   field is either a word ot defines (a command, a flag's name, a status) or
   the name and version of a tool in the public registry. Two ids go with
   it, both random: one for this run of ot, and one for this copy of ot,
   which telemetry.go describes.

   Events are first written to a file under ot's home, one line each, and
   sent later in one request: at the end of a command that has just used the
   network anyway, or at the start of the next `ot run`. A command that only
   reads, such as `ot list`, never waits for the network, and what is waiting
   to be sent can be read with `ot telemetry show`. */

// Event names.
const (
	EvCommand     = "command"      // one run of ot
	EvToolInstall = "tool_install" // a tool was installed, updated or failed to install
	EvToolRemove  = "tool_remove"
	EvScanTool    = "scan_tool"  // how one tool did across the scans of one run
	EvToolCheck   = "tool_check" // `ot doctor` found an installed tool that does not start
	EvCrash       = "crash"      // ot itself panicked
	EvFirstRun    = "first_run"  // the first reported run in this home
)

// Statuses.
const (
	StOK     = "ok"
	StFailed = "failed"
	// StExit: ot did its part and the command still ended with a non-zero
	// status, as when a wrapped tool does or `ot doctor` finds a problem.
	StExit = "exit"
)

// Frame is one line of a stack trace: a function of ot or of Go itself.
type Frame struct {
	Function string `json:"function"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
}

// Event is one thing ot did. The fields here are all there is.
type Event struct {
	ID        string `json:"id"`
	Event     string `json:"event"`
	Run       string `json:"run"`
	Install   string `json:"install,omitempty"` // the random id of this copy of ot
	TS        string `json:"ts"`
	OTVersion string `json:"ot_version,omitempty"`
	// CI is true when the CI variable is set: a build machine, not a person.
	CI bool `json:"ci,omitempty"`

	// command
	Command string `json:"command,omitempty"`
	// Flags are the names of the flags that were given, never their values.
	Flags []string `json:"flags,omitempty"`
	// Installed is how many tools this copy of ot has installed.
	Installed int `json:"installed,omitempty"`

	// A tool of the public registry; one from the user's own manifests is
	// reported as "(local)" with no version.
	Tool    string `json:"tool,omitempty"`
	Method  string `json:"method,omitempty"`
	Version string `json:"version,omitempty"`
	// Action is "install", "update" or "reinstall"; Pin says where the
	// version came from: "pin", "latest" or "chosen".
	Action string `json:"action,omitempty"`
	Pin    string `json:"pin,omitempty"`

	Status     string `json:"status,omitempty"`
	ErrorType  string `json:"error_type,omitempty"`
	ErrorChain string `json:"error_chain,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`

	// scan_tool: how many scans the tool took part in, and how they ended.
	ScanKind   string `json:"scan_kind,omitempty"`
	Runs       int    `json:"runs,omitempty"`
	Failed     int    `json:"failed,omitempty"`
	TimedOut   int    `json:"timed_out,omitempty"`
	Unreadable int    `json:"unreadable,omitempty"`
	// Found is how many of those scans found anything, not how much.
	Found int `json:"found,omitempty"`

	// crash
	PanicType string `json:"panic_type,omitempty"`
	// Message is set only for an error of the Go runtime, such as an index
	// out of range, whose text is made of numbers and type names.
	Message string  `json:"message,omitempty"`
	Frames  []Frame `json:"frames,omitempty"`
}

// batch is one request to the site.
type batch struct {
	V      int               `json:"v"`
	OS     string            `json:"os"`
	Arch   string            `json:"arch"`
	Events []json.RawMessage `json:"events"`
}

const (
	// noticeVersion is raised when ot starts reporting something new, so
	// that the notice is shown again to people who saw an earlier one.
	noticeVersion = 2
	// The queue is dropped, oldest events and all, past this size: a
	// machine that can never reach the site must not fill its disk.
	maxQueueBytes = 256 << 10
	maxBatch      = 100
	// maxAge is how long an event may wait to be sent.
	maxAge = 7 * 24 * time.Hour
	// After a failed send, how long before the next try.
	retryEvery = 15 * time.Minute
	// A send that was cut short leaves its file behind; after this long
	// another run takes it over.
	staleAfter = 2 * time.Minute
)

// Notice reports whether the notice about reporting is still owed in this
// home, and records that it has now been given. The run that shows the
// notice reports nothing, so that it can be read, and reports turned off,
// before anything is sent.
func Notice(path string) bool {
	s := readSettings(path)
	if s.Notice >= noticeVersion {
		return false
	}
	// A home no notice was ever shown in is a new one.
	s.FirstRun = s.FirstRun || (s.Notice == 0 && !s.Noticed)
	s.Notice, s.Noticed = noticeVersion, true
	writeSettings(path, s)
	return true
}

// NoticeOwed reports whether the notice is still owed, without giving it.
func NoticeOwed(path string) bool { return readSettings(path).Notice < noticeVersion }

// Recorder collects the events of one run of ot. A nil Recorder does
// nothing, so callers need not check whether reporting is on.
type Recorder struct {
	settings, queue, url, version string
	run                           string
	ci                            bool
	http                          *http.Client

	mu      sync.Mutex
	pending []Event
}

// NewRecorder returns a recorder, or nil when reports are off.
func NewRecorder(settingsPath, queuePath, version string) *Recorder {
	if on, _ := Status(settingsPath, version); !on {
		return nil
	}
	return &Recorder{
		settings: settingsPath, queue: queuePath, url: URL(), version: version,
		run:  "run_" + uuidv7(time.Now()),
		ci:   os.Getenv("CI") != "",
		http: &http.Client{Timeout: 3 * time.Second},
	}
}

// Add records an event of this run.
func (r *Recorder) Add(e Event) {
	if r == nil {
		return
	}
	now := time.Now()
	e.ID, e.Run, e.OTVersion, e.CI = uuidv7(now), r.run, r.version, r.ci
	if e.TS == "" {
		e.TS = now.UTC().Format(time.RFC3339)
	}
	r.mu.Lock()
	r.pending = append(r.pending, e)
	r.mu.Unlock()
}

// Discard forgets the events of this run.
func (r *Recorder) Discard() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.pending = nil
	r.mu.Unlock()
}

// Save writes the events of this run to the queue. It never fails the
// command: an event that cannot be written is dropped.
func (r *Recorder) Save() {
	if r == nil {
		return
	}
	r.mu.Lock()
	events := r.pending
	r.pending = nil
	r.mu.Unlock()
	if len(events) == 0 {
		return
	}
	// A server that has run for hours may have had reports turned off since.
	s, on := reporting(r.settings)
	if !on {
		return
	}
	if s.FirstRun {
		first := Event{Event: EvFirstRun, Run: r.run, OTVersion: r.version, CI: r.ci, TS: events[0].TS, ID: uuidv7(time.Now())}
		events = append([]Event{first}, events...)
		s.FirstRun = false
		writeSettings(r.settings, s)
	}
	var lines bytes.Buffer
	for _, e := range events {
		e.Install = s.Install
		if data, err := json.Marshal(e); err == nil {
			lines.Write(data)
			lines.WriteByte('\n')
		}
	}
	appendQueue(r.queue, lines.Bytes())
}

// appendQueue adds lines to the queue file, starting it again if it has
// grown past what one machine should hold.
func appendQueue(path string, lines []byte) {
	if len(lines) == 0 {
		return
	}
	if fi, err := os.Stat(path); err == nil && fi.Size()+int64(len(lines)) > maxQueueBytes {
		os.Remove(path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	f.Write(lines)
	f.Close()
}

// Waiting returns the events that have not been sent yet, one JSON object
// per line, exactly as they will be sent.
func Waiting(queuePath string) []string {
	var out []string
	for _, path := range append([]string{queuePath}, sending(queuePath)...) {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				out = append(out, line)
			}
		}
	}
	return out
}

// Clear deletes the events that have not been sent.
func Clear(queuePath string) {
	os.Remove(queuePath)
	for _, path := range sending(queuePath) {
		os.Remove(path)
	}
}

// sending lists the files of sends that are under way or were cut short.
func sending(queuePath string) []string {
	files, _ := filepath.Glob(queuePath + ".sending.*")
	return files
}

// Flush sends what is waiting, and returns how many events the site took.
// What could not be sent goes back in the queue for a later run, and no new
// attempt is made for a while. It never fails the command.
func (r *Recorder) Flush(ctx context.Context) int {
	if r == nil {
		return 0
	}
	if s := readSettings(r.settings); time.Now().Before(s.RetryAfter) {
		return 0
	}
	// Take the queue for this run, so that two copies of ot started
	// together do not send the same events.
	mine := r.queue + ".sending." + strings.TrimPrefix(r.run, "run_")
	var claimed []string
	if err := os.Rename(r.queue, mine); err == nil {
		claimed = append(claimed, mine)
	}
	for _, path := range sending(r.queue) {
		if fi, err := os.Stat(path); err == nil && path != mine && time.Since(fi.ModTime()) > staleAfter {
			claimed = append(claimed, path)
		}
	}
	var lines []json.RawMessage
	cutoff := time.Now().Add(-maxAge)
	for _, path := range claimed {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			var e struct {
				TS string `json:"ts"`
			}
			if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &e) != nil {
				continue
			}
			if at, err := time.Parse(time.RFC3339, e.TS); err != nil || at.Before(cutoff) {
				continue
			}
			lines = append(lines, json.RawMessage(bytes.TrimSpace(line)))
		}
	}
	sent := 0
	for len(lines) > 0 {
		n := min(len(lines), maxBatch)
		if !r.post(ctx, lines[:n]) {
			break
		}
		sent += n
		lines = lines[n:]
	}
	for _, path := range claimed {
		os.Remove(path)
	}
	if len(lines) > 0 {
		var back bytes.Buffer
		for _, line := range lines {
			back.Write(line)
			back.WriteByte('\n')
		}
		appendQueue(r.queue, back.Bytes())
		s := readSettings(r.settings)
		s.RetryAfter = time.Now().Add(retryEvery).UTC()
		writeSettings(r.settings, s)
	}
	return sent
}

// post sends one batch. It reports false only when a later try could do
// better: the site could not be reached or had a fault of its own. A batch
// the site refuses is not sent again.
func (r *Recorder) post(ctx context.Context, events []json.RawMessage) bool {
	body, err := json.Marshal(batch{V: 2, OS: runtime.GOOS, Arch: runtime.GOARCH, Events: events})
	if err != nil {
		return true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(body))
	if err != nil {
		return true
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "ot/"+r.version)
	resp, err := r.http.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode < 500
}

// Crash describes a panic of ot's own: the type of what was thrown and the
// functions it passed through. The value itself is left out unless the Go
// runtime raised it, since anything else could hold a target.
func Crash(recovered any) Event {
	e := Event{Event: EvCrash, Status: StFailed, PanicType: clip(fmt.Sprintf("%T", recovered), 80)}
	if re, ok := recovered.(runtime.Error); ok {
		e.Message = clip(re.Error(), 200)
	}
	pcs := make([]uintptr, 48)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		f, more := frames.Next()
		if f.Function != "" && len(e.Frames) < 30 {
			e.Frames = append(e.Frames, Frame{Function: clip(f.Function, 160), File: sourceFile(f.File), Line: f.Line})
		}
		if !more {
			break
		}
	}
	return e
}

// sourceFile keeps the last two parts of a source path, "cli/scan.go". The
// rest is where the code was built, which can name a person.
func sourceFile(path string) string {
	// Both separators on every system: the path is the one of the machine
	// that built ot, which need not be the kind of machine it runs on.
	parts := strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) > 2 {
		parts = parts[len(parts)-2:]
	}
	return clip(strings.Join(parts, "/"), 80)
}

// ErrorChain lists the Go types an error is made of, outermost first, such
// as "*url.Error>*net.OpError>*net.DNSError". It tells kinds of failure
// apart without the message, which can name a target or a file.
func ErrorChain(err error) string {
	var parts []string
	seen := map[string]bool{}
	var walk func(error, int)
	walk = func(e error, depth int) {
		if e == nil || depth > 12 {
			return
		}
		name := fmt.Sprintf("%T", e)
		switch v := e.(type) {
		case syscall.Errno:
			name = "errno:" + strconv.Itoa(int(v))
		case *exec.ExitError:
			name = "*exec.ExitError:" + strconv.Itoa(v.ExitCode())
			if sig := oserr.Signal(v); sig > 0 {
				name = "*exec.ExitError:signal-" + strconv.Itoa(sig)
			}
		case interface{ HTTPStatus() int }:
			name += ":" + strconv.Itoa(v.HTTPStatus())
		case interface{ ChainDetail() string }:
			// A word of ot's own for the step that failed, such as "uv-venv".
			if d := v.ChainDetail(); chainDetail.MatchString(d) {
				name += ":" + d
			}
		}
		switch name {
		// What fmt.Errorf and errors.New make says nothing about the kind.
		case "*fmt.wrapError", "*fmt.wrapErrors", "*errors.errorString", "*errors.joinError":
		default:
			if !seen[name] {
				seen[name] = true
				parts = append(parts, name)
			}
		}
		switch u := e.(type) {
		case interface{ Unwrap() error }:
			walk(u.Unwrap(), depth+1)
		case interface{ Unwrap() []error }:
			for _, inner := range u.Unwrap() {
				walk(inner, depth+1)
			}
		}
	}
	walk(err, 0)
	return clip(strings.Join(parts, ">"), 160)
}

// chainDetail is the form of a step's name in an error chain: a word ot
// wrote, never anything read from a tool or typed by the user.
var chainDetail = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)

// kindForm is the form of a kind an error names for itself.
var kindForm = regexp.MustCompile(`^[a-z][a-z0-9_]{0,23}$`)

// Kind puts a failed command into one of a few groups, finer than
// ErrorType where the command is not an MCP call.
//
// What an error is decides its kind before what it says does. The message
// of a failed install holds what the installer printed, and the message of
// a refused target holds the target, so a word found in either says nothing
// about the kind: uv printing "Downloading numpy" before a build failed is
// not a network failure. An error that knows its own kind (ErrorKind) is
// believed first, then the Go types in it, and the message is read only
// when it is ot's own from start to end.
func Kind(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	var own interface{ ErrorKind() string }
	if errors.As(err, &own) {
		if k := own.ErrorKind(); kindForm.MatchString(k) {
			return k
		}
	}
	var netErr net.Error
	var urlErr *url.Error
	var exit *exec.ExitError
	var answered interface{ HTTPStatus() int }
	if errors.As(err, &answered) {
		switch answered.HTTPStatus() {
		case http.StatusNotFound:
			return "not_found"
		case http.StatusForbidden, http.StatusTooManyRequests:
			return "rate_limited"
		}
		return "network"
	}
	switch {
	case errors.As(err, &exit):
		// Another program failed. Its output may be in the message, so the
		// message is not read.
		return "subprocess"
	case errors.As(err, &urlErr), errors.As(err, &netErr) && !isErrno(netErr):
		return "network"
	}
	// A file that could not be opened, written or started.
	if r := oserr.Reason(err); r != "" {
		return r
	}
	if t := ErrorType(err); t != "Error" {
		return t
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "interrupted"):
		return "cancelled"
	case strings.Contains(msg, "checksum mismatch"), strings.Contains(msg, "signature"):
		return "checksum"
	case strings.Contains(msg, "downloading "), strings.Contains(msg, ": http "):
		return "network"
	case strings.Contains(msg, "unknown command"), strings.Contains(msg, "unknown flag"), strings.Contains(msg, "unknown shorthand"),
		strings.Contains(msg, "arg(s)"), strings.Contains(msg, "not both"), strings.Contains(msg, "flag needs an argument"),
		strings.Contains(msg, "invalid argument"):
		return "usage"
	case strings.Contains(msg, "no install method"), strings.Contains(msg, "not available for"), strings.Contains(msg, "cannot be installed on"):
		return "unsupported"
	}
	return "Error"
}

// isErrno reports whether err is a bare error number. Go gives every one
// the methods of a network error, that of a file it cannot read included.
func isErrno(err error) bool {
	_, ok := err.(syscall.Errno)
	return ok
}

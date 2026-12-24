package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// site is a stand-in for otinstaller.com that keeps what it is sent.
type site struct {
	mu      sync.Mutex
	batches []batch
	status  int
	srv     *httptest.Server
}

func newSite(t *testing.T) *site {
	t.Helper()
	s := &site{status: http.StatusNoContent}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var b batch
		s.mu.Lock()
		defer s.mu.Unlock()
		if json.Unmarshal(body, &b) == nil && s.status < 300 {
			s.batches = append(s.batches, b)
		}
		w.WriteHeader(s.status)
	}))
	t.Cleanup(s.srv.Close)
	clearEnv(t)
	t.Setenv("OT_TELEMETRY_URL", s.srv.URL)
	return s
}

// events returns every event the site has taken.
func (s *site) events(t *testing.T) []Event {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Event
	for _, b := range s.batches {
		for _, raw := range b.Events {
			var e Event
			if err := json.Unmarshal(raw, &e); err != nil {
				t.Fatal(err)
			}
			out = append(out, e)
		}
	}
	return out
}

func home(t *testing.T) (settings, queue string) {
	dir := t.TempDir()
	return filepath.Join(dir, "telemetry.json"), filepath.Join(dir, "telemetry-queue.jsonl")
}

func TestNoticeIsGivenOnceAndAgainWhenReportingWidens(t *testing.T) {
	path, _ := home(t)
	if !NoticeOwed(path) || !Notice(path) {
		t.Fatal("a new home is owed the notice")
	}
	if NoticeOwed(path) || Notice(path) {
		t.Fatal("the notice was given twice")
	}
	if s := readSettings(path); !s.FirstRun || !s.Noticed {
		t.Errorf("settings = %+v; want a first run, and the mark earlier copies of ot read", s)
	}

	// Someone who saw only the notice about `ot mcp` is told about the rest,
	// and is not a new user.
	old, _ := home(t)
	writeSettings(old, settings{Noticed: true})
	if !Notice(old) {
		t.Fatal("a home that saw only the earlier notice is owed the new one")
	}
	if readSettings(old).FirstRun {
		t.Error("a home that has reported before was counted as new")
	}

	// The notice must not undo a choice already made.
	off, _ := home(t)
	SetEnabled(off, false)
	Notice(off)
	if s := readSettings(off); s.Enabled == nil || *s.Enabled {
		t.Fatal("the notice changed the enabled setting")
	}
}

func TestNoRecorderWhenReportsAreOff(t *testing.T) {
	newSite(t)
	path, queue := home(t)
	SetEnabled(path, false)
	r := NewRecorder(path, queue, "1.2.3")
	if r != nil {
		t.Fatal("a recorder was made although reports are off")
	}
	// A nil recorder is safe to use and does nothing.
	r.Add(Event{Event: EvCommand})
	r.Save()
	r.Discard()
	if r.Flush(context.Background()) != 0 || len(Waiting(queue)) != 0 {
		t.Error("something was recorded with reports off")
	}
}

func TestEventsWaitInTheQueueUntilTheyAreSent(t *testing.T) {
	s := newSite(t)
	path, queue := home(t)
	Notice(path)

	r := NewRecorder(path, queue, "1.2.3")
	r.Add(Event{Event: EvToolInstall, Tool: "sherlock", Method: "uv", Version: "0.16.2", Status: StOK})
	r.Add(Event{Event: EvCommand, Command: "install", Status: StOK})
	if len(Waiting(queue)) != 0 {
		t.Fatal("events reached the queue before they were saved")
	}
	r.Save()
	// The first report from a home says so, once.
	waiting := Waiting(queue)
	if len(waiting) != 3 || !strings.Contains(waiting[0], `"event":"first_run"`) {
		t.Fatalf("the queue holds %q; want first_run and the two events", waiting)
	}
	if len(s.events(t)) != 0 {
		t.Fatal("saving sent something")
	}

	if n := r.Flush(context.Background()); n != 3 {
		t.Fatalf("Flush sent %d; want 3", n)
	}
	if left := Waiting(queue); len(left) != 0 {
		t.Errorf("after a send the queue still holds %q", left)
	}
	got := s.events(t)
	if len(got) != 3 {
		t.Fatalf("the site took %d events; want 3", len(got))
	}
	ids := map[string]bool{}
	for _, e := range got {
		if e.Run != got[0].Run || !strings.HasPrefix(e.Run, "run_") || e.OTVersion != "1.2.3" || e.ID == "" || e.TS == "" {
			t.Errorf("event %+v lacks what every event carries", e)
		}
		ids[e.ID] = true
	}
	if len(ids) != 3 {
		t.Error("two events share an id, so the site could not tell a repeat from a second event")
	}
	if b := s.batches[0]; b.V != 2 || b.OS == "" || b.Arch == "" {
		t.Errorf("the request was %+v; want version 2 with the system", b)
	}

	// A second run is a new id and no second first_run.
	r2 := NewRecorder(path, queue, "1.2.3")
	r2.Add(Event{Event: EvCommand, Command: "list"})
	r2.Save()
	if w := Waiting(queue); len(w) != 1 || strings.Contains(w[0], got[0].Run) {
		t.Errorf("the second run queued %q; want one event under a new run id", w)
	}
}

func TestAFailedSendKeepsTheEventsAndWaitsBeforeTheNextTry(t *testing.T) {
	s := newSite(t)
	path, queue := home(t)
	Notice(path)
	r := NewRecorder(path, queue, "1.2.3")
	r.Add(Event{Event: EvCommand, Command: "scan"})
	r.Save()
	before := len(Waiting(queue))

	s.mu.Lock()
	s.status = http.StatusBadGateway
	s.mu.Unlock()
	if n := r.Flush(context.Background()); n != 0 {
		t.Fatalf("Flush reported %d sent to a site that is down", n)
	}
	if got := len(Waiting(queue)); got != before {
		t.Fatalf("after a failed send the queue holds %d events; want the %d it had", got, before)
	}
	if !readSettings(path).RetryAfter.After(time.Now()) {
		t.Fatal("no wait was set after a failed send")
	}

	// The site is back, and still nothing is tried until the wait is over.
	s.mu.Lock()
	s.status = http.StatusNoContent
	s.mu.Unlock()
	if n := r.Flush(context.Background()); n != 0 {
		t.Fatal("a send was tried before the wait was over")
	}
	set := readSettings(path)
	set.RetryAfter = time.Now().Add(-time.Minute)
	writeSettings(path, set)
	if n := r.Flush(context.Background()); n != before {
		t.Fatalf("Flush sent %d after the wait; want %d", n, before)
	}

	// What the site refuses is not sent again: a later try cannot do better.
	r.Add(Event{Event: EvCommand, Command: "scan"})
	r.Save()
	s.mu.Lock()
	s.status = http.StatusBadRequest
	s.mu.Unlock()
	r.Flush(context.Background())
	if left := Waiting(queue); len(left) != 0 {
		t.Errorf("events the site refused are still waiting: %q", left)
	}
}

func TestTheQueueDropsWhatIsOldBrokenOrTooMuch(t *testing.T) {
	s := newSite(t)
	path, queue := home(t)
	Notice(path)
	set := readSettings(path)
	set.FirstRun = false
	writeSettings(path, set)

	old := Event{ID: "a", Event: EvCommand, Run: "run_x", TS: time.Now().Add(-8 * 24 * time.Hour).UTC().Format(time.RFC3339)}
	fresh := Event{ID: "b", Event: EvCommand, Run: "run_x", TS: time.Now().UTC().Format(time.RFC3339)}
	a, _ := json.Marshal(old)
	b, _ := json.Marshal(fresh)
	appendQueue(queue, []byte(string(a)+"\nnot json\n\n"+string(b)+"\n"))
	// A send that was cut short long ago is taken over.
	stale := queue + ".sending.gone"
	c, _ := json.Marshal(Event{ID: "c", Event: EvCommand, Run: "run_y", TS: fresh.TS})
	os.WriteFile(stale, append(c, '\n'), 0o600)
	long := time.Now().Add(-time.Hour)
	os.Chtimes(stale, long, long)

	r := NewRecorder(path, queue, "1.2.3")
	if n := r.Flush(context.Background()); n != 2 {
		t.Fatalf("Flush sent %d; want the fresh event and the one from the cut-short send", n)
	}
	for _, e := range s.events(t) {
		if e.ID == "a" {
			t.Error("an event more than a week old was sent")
		}
	}
	if files, _ := filepath.Glob(queue + "*"); len(files) != 0 {
		t.Errorf("files were left behind: %v", files)
	}

	// A machine that never reaches the site does not fill its disk.
	appendQueue(queue, make([]byte, maxQueueBytes-10))
	appendQueue(queue, []byte(string(b)+"\n"))
	if fi, err := os.Stat(queue); err != nil || fi.Size() > 1024 {
		t.Errorf("the queue was not started again when it grew too large: %v", err)
	}

	Clear(queue)
	if len(Waiting(queue)) != 0 {
		t.Error("Clear left events waiting")
	}
}

func TestALargeQueueIsSentInSeveralRequests(t *testing.T) {
	s := newSite(t)
	path, queue := home(t)
	r := NewRecorder(path, queue, "1.2.3")
	for i := 0; i < maxBatch+20; i++ {
		r.Add(Event{Event: EvCommand, Command: "list"})
	}
	r.Save()
	if n := r.Flush(context.Background()); n != maxBatch+20 {
		t.Fatalf("Flush sent %d; want %d", n, maxBatch+20)
	}
	if len(s.batches) != 2 || len(s.batches[0].Events) != maxBatch {
		t.Errorf("the events went in %d requests; want two, the first full", len(s.batches))
	}
}

func TestCrashHoldsWhereAndNotWhat(t *testing.T) {
	crash := func(throw func()) (e Event) {
		defer func() { e = Crash(recover()) }()
		throw()
		return
	}

	// What ot throws itself could hold a target, so only its type is kept.
	e := crash(func() { panic("could not read report for jane@example.com") })
	if e.PanicType != "string" || e.Message != "" {
		t.Errorf("a panic with a message was reported as %q, %q; want the type alone", e.PanicType, e.Message)
	}
	e = crash(func() { panic(fmt.Errorf("scan of %s failed", "example.com")) })
	if e.Message != "" {
		t.Errorf("an error's text was reported: %q", e.Message)
	}

	// What the Go runtime throws is numbers and type names.
	e = crash(func() {
		var list []int
		_ = list[len(os.Args)+5]
	})
	if !strings.Contains(e.Message, "index out of range") || e.PanicType != "runtime.boundsError" {
		t.Errorf("a runtime error was reported as %q, %q", e.PanicType, e.Message)
	}
	if len(e.Frames) == 0 {
		t.Fatal("no stack was recorded")
	}
	found := false
	for _, f := range e.Frames {
		if strings.Contains(f.Function, "TestCrashHoldsWhereAndNotWhat") {
			found = true
		}
		// No frame may say where on a disk the code was built.
		if strings.Count(f.File, "/") > 1 || strings.Contains(f.File, "\\") || filepath.IsAbs(f.File) {
			t.Errorf("frame %+v holds more of a path than its last two parts", f)
		}
	}
	if !found {
		t.Errorf("the stack does not reach the function that panicked: %+v", e.Frames)
	}
	data, _ := json.Marshal(e)
	if strings.Contains(string(data), "example.com") {
		t.Errorf("the crash report names a target: %s", data)
	}
}

func TestSourceFile(t *testing.T) {
	for in, want := range map[string]string{
		"github.com/otinstaller/otinstaller/internal/cli/scan.go":            "cli/scan.go",
		`C:\Users\someone\go\src\ot\internal\cli\scan.go`:                    "cli/scan.go",
		"/home/someone/go/pkg/mod/github.com/spf13/cobra@v1.10.2/command.go": "cobra@v1.10.2/command.go",
		"runtime/panic.go": "runtime/panic.go",
		"main.go":          "main.go",
	} {
		if got := sourceFile(in); got != want {
			t.Errorf("sourceFile(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestErrorChainNamesKindsAndNothingElse(t *testing.T) {
	dns := &net.DNSError{Err: "no such host", Name: "secret-target.example"}
	wrapped := fmt.Errorf("downloading %s: %w", "https://secret-target.example/file",
		&url.Error{Op: "Get", URL: "https://secret-target.example/file", Err: &net.OpError{Op: "dial", Err: dns}})
	got := ErrorChain(wrapped)
	if got != "*url.Error>*net.OpError>*net.DNSError" {
		t.Errorf("ErrorChain = %q", got)
	}
	if strings.Contains(got, "secret") {
		t.Errorf("the chain holds part of the message: %q", got)
	}

	path := &fs.PathError{Op: "open", Path: "/home/someone/case.json", Err: fs.ErrPermission}
	if got := ErrorChain(fmt.Errorf("saving: %w", path)); strings.Contains(got, "someone") || !strings.HasPrefix(got, "*fs.PathError") {
		t.Errorf("ErrorChain = %q; want the kinds and no path", got)
	}
	// Plain messages have no kind worth reporting.
	if got := ErrorChain(errors.New("nothing to say")); got != "" {
		t.Errorf("ErrorChain of a plain error = %q; want nothing", got)
	}
	if got := ErrorChain(errors.Join(errors.New("a"), path)); !strings.HasPrefix(got, "*fs.PathError") {
		t.Errorf("ErrorChain did not look inside a joined error: %q", got)
	}
	if ErrorChain(nil) != "" {
		t.Error("ErrorChain(nil) is not empty")
	}
}

func TestKind(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{context.DeadlineExceeded, "timeout"},
		{errors.New("interrupted"), "cancelled"},
		{errors.New("checksum mismatch for acme.zip"), "checksum"},
		// A checksum list that is not there is a missing release, not a bad download.
		{fmt.Errorf("fetching checksums.txt: %w", answered(404)), "not_found"},
		{fmt.Errorf("asking GitHub: %w", answered(403)), "rate_limited"},
		{fmt.Errorf("asking GitHub: %w", answered(502)), "network"},
		{fmt.Errorf("installing acme: %w", &url.Error{Op: "Get", URL: "https://example.com", Err: errors.New("refused")}), "network"},
		{errors.New(`unknown flag: --nope`), "usage"},
		{errors.New(`unknown tool "sherlok"`), "validation"},
		// Go gives an error number the methods of a network error. 0.6.0
		// reported a file it could not open as "network".
		{fmt.Errorf("unpacking acme.zip: %w", &fs.PathError{Op: "open", Path: "acme.zip", Err: syscall.EACCES}), "permission"},
		{fmt.Errorf("starting acme: %w", &fs.PathError{Op: "fork/exec", Path: "acme", Err: syscall.Errno(7)}), "Error"},
		{errors.New("something else"), "Error"},
	} {
		if got := Kind(c.err); got != c.want {
			t.Errorf("Kind(%v) = %q; want %q", c.err, got, c.want)
		}
	}
}

// answered is an error that carries the status a server answered with, as
// the download code's own does.
type answered int

func (a answered) Error() string   { return fmt.Sprintf("HTTP %d", int(a)) }
func (a answered) HTTPStatus() int { return int(a) }

// The fields of an event are the whole of what can be reported. A new one
// has to be added here on purpose, and to the README and the privacy page.
func TestEventHasOnlyTheFieldsThatAreDocumented(t *testing.T) {
	want := []string{
		"id", "event", "run", "install", "ts", "ot_version", "ci",
		"command", "flags", "installed",
		"tool", "method", "version", "action", "pin",
		"status", "error_type", "error_chain", "duration_ms",
		"scan_kind", "runs", "failed", "timed_out", "unreadable", "found",
		"panic_type", "message", "frames",
	}
	var got []string
	typ := reflect.TypeOf(Event{})
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		got = append(got, name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("an event holds\n%v\nwant\n%v", got, want)
	}
}

func TestEveryReportCarriesTheIdOfThisCopyOfOt(t *testing.T) {
	s := newSite(t)
	path, queue := home(t)
	Notice(path)
	if Install(path) != "" {
		t.Fatal("an id was made before anything was reported")
	}
	for _, cmd := range []string{"install", "list"} {
		r := NewRecorder(path, queue, "1.2.3")
		r.Add(Event{Event: EvCommand, Command: cmd, Status: StOK})
		r.Save()
		r.Flush(context.Background())
	}
	// Random bits alone: a version 4 UUID, which does not even say when it was made.
	id := Install(path)
	if len(id) != 40 || !strings.HasPrefix(id, "ins_") || id[18] != '4' || !installForm(id) {
		t.Fatalf("the id is %q; want ins_ and a version 4 UUID", id)
	}
	runs := map[string]bool{}
	got := s.events(t)
	for _, e := range got {
		if e.Install != id {
			t.Errorf("event %+v does not carry the id %s", e, id)
		}
		runs[e.Run] = true
	}
	if len(got) != 3 || len(runs) != 2 {
		t.Errorf("the site took %d events of %d runs; want 3 of 2", len(got), len(runs))
	}

	// Turning reports off deletes the id, and turning them on starts a new one.
	SetEnabled(path, false)
	if Install(path) != "" {
		t.Fatal("the id outlived `ot telemetry off`")
	}
	SetEnabled(path, true)
	r := NewRecorder(path, queue, "1.2.3")
	r.Add(Event{Event: EvCommand, Command: "list", Status: StOK})
	r.Save()
	if next := Install(path); !installForm(next) || next == id {
		t.Errorf("after off and on the id is %q; want a new one, not %q", next, id)
	}
}

func TestAnIdThatIsNotOursIsReplaced(t *testing.T) {
	newSite(t)
	path, queue := home(t)
	Notice(path)
	s := readSettings(path)
	s.Install = "jane@example.com"
	writeSettings(path, s)
	r := NewRecorder(path, queue, "1.2.3")
	r.Add(Event{Event: EvCommand, Command: "list", Status: StOK})
	r.Save()
	if id := Install(path); !installForm(id) {
		t.Errorf("the id is still %q", id)
	}
	if waiting := strings.Join(Waiting(queue), ""); strings.Contains(waiting, "jane") {
		t.Errorf("what was typed into the settings file is waiting to be sent: %s", waiting)
	}
}

func TestReportsTurnedOffWhileOtRunsAreNotMade(t *testing.T) {
	s := newSite(t)
	path, queue := home(t)
	Notice(path)
	// `ot mcp` runs for hours; `ot telemetry off` in another terminal has to hold for it.
	r := NewRecorder(path, queue, "1.2.3")
	c := New(path, "1.2.3")
	SetEnabled(path, false)
	r.Add(Event{Event: EvToolInstall, Tool: "sherlock", Status: StOK})
	r.Save()
	c.Send(Report{Event: "tools_list"}, time.Now())
	c.Close()
	if len(Waiting(queue)) != 0 || Install(path) != "" || len(s.batches) != 0 {
		t.Errorf("reports were off, yet %d event(s) wait, %d request(s) were sent and the id is %q", len(Waiting(queue)), len(s.batches), Install(path))
	}
}

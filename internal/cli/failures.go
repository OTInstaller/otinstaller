package cli

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/otinstaller/otinstaller/internal/backend"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/ui"
)

/* How a failure is told to the user once and reported once.

   One cause can fail many tools: a server that cannot be reached fails
   every download from it, and a uv that cannot be installed fails every
   Python tool. Such a cause is printed once, reported once, with the tool
   it was met on, and the tools after it are left alone and listed. */

// kindError gives an error of ot's own wording the kind a usage report
// names for it, so that the kind is not guessed from the words, which can
// hold what the user typed.
type kindError struct {
	kind string
	err  error
}

func (e *kindError) Error() string     { return e.err.Error() }
func (e *kindError) Unwrap() error     { return e.err }
func (e *kindError) ErrorKind() string { return e.kind }

// usageErr marks an error as the user's to fix: a missing target, a name ot
// does not know, a flag that does not fit. It is not a fault of ot's.
func usageErr(err error) error {
	if err == nil {
		return nil
	}
	return &kindError{"usage", err}
}

func usagef(format string, args ...any) error { return usageErr(fmt.Errorf(format, args...)) }

// reported wraps the error of an install that has an event of its own in
// this run's report. The command that ran it does not report the cause a
// second time.
type reported struct{ err error }

func (e *reported) Error() string { return e.err.Error() }
func (e *reported) Unwrap() error { return e.err }

// notTried is the error of an install ot did not start, because something
// it needs has already failed in this run. cause is that failure, which has
// been reported where it happened.
type notTried struct {
	why   string
	cause error
}

func (e *notTried) Error() string { return e.why + ": " + e.cause.Error() }
func (e *notTried) Unwrap() error { return e.cause }

// blocked says why installing with method m cannot work in this run, or
// nil. It asks nothing of the network: it only remembers.
func (a *app) blocked(t *registry.Tool, m *registry.Method) error {
	python := m.Method == registry.UV || m.Method == registry.Source
	if m.Method == registry.GitHub || m.Method == registry.Source {
		if down := a.env.Down(a.env.GitHubURL); down != nil {
			return &notTried{hostOf(a.env.GitHubURL) + " cannot be reached", down}
		}
	}
	if python && a.uvFailed != nil {
		return a.uvFailed
	}
	if python && a.uvOffline != nil {
		return &notTried{"uv could not connect to the servers Python packages come from", a.uvOffline}
	}
	return nil
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Hostname()
	}
	return raw
}

// installRun keeps track of the installs of one command: which failed,
// which were not tried, and which causes have been printed.
type installRun struct {
	total   int
	failed  []string
	skipped []string
	// said holds the causes already printed.
	said map[string]bool
	// unreported is the first failure that has no event of its own.
	unreported error
}

// fail prints why a tool was not installed, unless the same cause was
// printed for an earlier tool, and counts it.
func (r *installRun) fail(name string, err error) {
	if r.said == nil {
		r.said = map[string]bool{}
	}
	var nt *notTried
	if errors.As(err, &nt) {
		r.skipped = append(r.skipped, name)
		if key := causeKey(nt.cause); !r.said[key] {
			r.said[key] = true
			info("%s %v", ui.Fail(), nt)
			r.advise(nt.cause)
		}
		return
	}
	r.failed = append(r.failed, name)
	info("%s %v", ui.Fail(), err)
	r.advise(err)
	var rep *reported
	if !errors.As(err, &rep) && r.unreported == nil {
		r.unreported = err
	}
	// The same failure is what later tools are not tried for.
	r.said[causeKey(err)] = true
}

// causeKey tells one cause from another: a server by its name, a failed
// command by itself.
func causeKey(err error) string {
	var down *backend.UnreachableError
	if errors.As(err, &down) {
		return "host " + down.Host
	}
	var ce *backend.CommandError
	if errors.As(err, &ce) {
		return fmt.Sprintf("command %p", ce)
	}
	return fmt.Sprintf("%p", err)
}

// advise adds what to do about a server that cannot be reached, or a file
// the system refused.
func (r *installRun) advise(err error) {
	var down *backend.UnreachableError
	if errors.As(err, &down) {
		info("  %s", down.Advice())
	} else if advice := backend.FileAdvice(err); advice != "" {
		info("  %s", advice)
	}
}

// any reports whether an install failed or was not tried.
func (r *installRun) any() bool { return len(r.failed)+len(r.skipped) > 0 }

// summary prints the totals of a run of several installs.
func (r *installRun) summary() {
	if r.total < 2 {
		return
	}
	if len(r.failed) > 0 {
		info("%s %d of %d tools failed to install: %s", ui.Fail(), len(r.failed), r.total, strings.Join(r.failed, ", "))
	}
	if len(r.skipped) > 0 {
		info("%s %d %s not tried, for a reason given above: %s", ui.Dim("-"), len(r.skipped), plural(len(r.skipped), "was", "were"), strings.Join(r.skipped, ", "))
	}
}

// err is what the command ends with. Every failure has been printed, so it
// carries no message; it carries a cause only when no install reported one.
func (r *installRun) err() error {
	if !r.any() {
		return nil
	}
	return &exitError{code: 1, cause: r.unreported}
}

// because is a message of its own for a cause that was printed before it.
type because struct {
	msg   string
	cause error
}

func (e *because) Error() string { return e.msg }
func (e *because) Unwrap() error { return e.cause }

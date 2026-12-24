package backend

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"

	"github.com/otinstaller/otinstaller/internal/oserr"
)

/* Errors that know what kind of failure they are.

   A usage report names the kind of a failure and never its text, so the
   kind has to be worked out here, where the text is. ot reads what an
   installer printed, on this machine, and keeps one word of its own for it
   (`network`, `build_failed`, ...). That word is all a report holds; the
   output itself stays in the message the user sees. */

// The reasons a command ot ran for an install can fail for. Each is also
// the kind a usage report names.
const (
	ReasonSubprocess    = "subprocess"     // it failed, and ot cannot tell why
	ReasonCancelled     = "cancelled"      // the user interrupted it
	ReasonNetwork       = "network"        // it could not download something
	ReasonTLS           = "tls"            // it did not trust a server's certificate
	ReasonPythonMissing = "python_missing" // no Python to run the tool on
	ReasonBuildFailed   = "build_failed"   // a package had to be compiled, and that failed
	ReasonUnsatisfiable = "unsatisfiable"  // the packages asked for do not fit together
	ReasonPermission    = "permission"     // a file or directory could not be written
	ReasonInUse         = "in_use"         // a file is held open by a running program
	ReasonDiskFull      = "disk_full"
	ReasonUVUsage       = "uv_usage" // uv did not know the command: another version than ot expects
	ReasonKilled        = "killed"   // the system ended it, with a signal
	// A package manager of the system failed; what it printed was shown as
	// it came and is not read.
	ReasonPackageManager = "package_manager"
)

// CommandError is a command ot ran to install a tool, and which failed.
type CommandError struct {
	// Step names the command in ot's own words, such as "uv-tool-install".
	Step string
	// Reason is one of the Reason constants.
	Reason string
	// Unreachable is true when the command could not connect at all, so
	// that the next one would fail the same way.
	Unreachable bool
	// What is the start of the message, and Output what the command printed.
	What   string
	Output string
	Err    error
}

func (e *CommandError) Error() string {
	msg := fmt.Sprintf("%s failed (%v)", e.What, e.Err)
	if strings.TrimSpace(e.Output) != "" {
		msg += ":\n" + indent(e.Output)
	}
	if hint := reasonHint(e.Reason); hint != "" {
		msg += "\n\n  " + hint
	}
	return msg
}

func (e *CommandError) Unwrap() error { return e.Err }

// ErrorKind is the kind a usage report names for this failure.
func (e *CommandError) ErrorKind() string { return e.Reason }

// ChainDetail is the step that failed, for a report's chain of error types.
func (e *CommandError) ChainDetail() string { return e.Step }

// commandError describes a failed run of uv. ctx is the one it ran under.
func commandError(ctx context.Context, step, what, output string, err error) *CommandError {
	e := &CommandError{Step: step, What: what, Output: output, Err: err}
	if ctx != nil && ctx.Err() != nil {
		e.Reason = ReasonCancelled
		return e
	}
	switch sig := oserr.Signal(err); sig {
	case 0:
		e.Reason, e.Unreachable = uvReason(output)
	case 1, 2, 15: // SIGHUP, SIGINT, SIGTERM: someone asked it to stop
		e.Reason = ReasonCancelled
	default:
		e.Reason = ReasonKilled
	}
	return e
}

// uvReason reads what uv printed when it failed and names the reason, and
// whether uv could not connect at all. The order matters: a build can fail
// because a download did, and then the download is the reason.
func uvReason(output string) (reason string, unreachable bool) {
	out := strings.ToLower(output)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(out, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("error: unexpected argument", "error: unrecognized subcommand", "error: invalid value", "error: the argument"):
		return ReasonUVUsage, false
	case has("no interpreter found"):
		return ReasonPythonMissing, false
	case has("invalid peer certificate", "certificate verify failed", "unknownissuer", "self-signed certificate", "self signed certificate"):
		return ReasonTLS, true
	case has("dns error", "failed to lookup address", "tcp connect error", "client error (connect)", "no route to host",
		"network is unreachable", "connection refused", "actively refused"):
		return ReasonNetwork, true
	case has("failed to fetch", "failed to download", "error sending request", "request failed after", "connection reset",
		"operation timed out", "connection timed out"):
		return ReasonNetwork, false
	case has("no space left on device", "not enough space on the disk", "os error 28)", "os error 112)"):
		return ReasonDiskFull, false
	// Before the files in use: on Windows a build that failed also says it
	// could not delete its own working directory.
	case has("failed to build", "build backend returned an error"):
		return ReasonBuildFailed, false
	case has("being used by another process", "os error 32)"):
		return ReasonInUse, false
	case has("no solution found when resolving"):
		return ReasonUnsatisfiable, false
	case has("permission denied", "access is denied"):
		return ReasonPermission, false
	}
	return ReasonSubprocess, false
}

// reasonHint says in plain words what a reason means and what to do.
func reasonHint(reason string) string {
	switch reason {
	case ReasonNetwork:
		return "uv could not download what the tool needs. Python packages come from pypi.org and files.pythonhosted.org, and Python itself from github.com: check that this machine can reach them (connection, proxy, firewall), then run the command again."
	case ReasonTLS:
		return "uv did not trust the certificate a server showed. On a network that inspects HTTPS, set UV_SYSTEM_CERTS=1 (UV_NATIVE_TLS=1 for an older uv) so that uv trusts what this system trusts, then run the command again."
	case ReasonPythonMissing:
		return "uv found no Python it can run this tool on, and could not download one. Install that version of Python, or let uv download it (it does unless UV_PYTHON_DOWNLOADS or UV_OFFLINE says otherwise), then run the command again."
	case ReasonBuildFailed:
		return "A package has no ready-made build for the Python uv chose, so it had to be compiled here, and that failed: usually there is no C compiler on this machine. Install one, or if UV_PYTHON is set, unset it so that ot can choose a Python that has a ready-made build, then run the command again."
	case ReasonUVUsage:
		return "The uv on this machine did not accept the command, so it is probably older than ot expects. Update it (`uv self update`), or take it off PATH and ot installs its own copy."
	case ReasonInUse:
		return "A file of the tool is in use. Close the tool if it is running, then run the command again."
	case ReasonDiskFull:
		return "The disk is full."
	case ReasonKilled:
		return "The system stopped uv while it was working, and again when ot tried with less at a time. Either memory ran out, or this system does not allow something uv does, as happens in a container, a sandbox or a Linux environment on a phone. Tools that do not need uv, such as subfinder and phoneinfoga, still install."
	case ReasonPermission:
		return "A file or directory could not be written. Check who owns ot's directory (OT_HOME, by default ~/.ot) and uv's cache."
	}
	return ""
}

// FileAdvice says what to do about a file the system would not let ot
// write, open or start, or "" when err is not about one.
func FileAdvice(err error) string {
	var ce *CommandError
	if errors.As(err, &ce) {
		return "" // it carries its own
	}
	switch oserr.Reason(err) {
	case oserr.Blocked:
		return "Antivirus software or a policy on this machine blocked the file. Security tools are often flagged for what they can do, and ot had checked that a download is the file its maker published. If you want the tool, allow it in your antivirus (on Windows: Windows Security, Protection history), then run the command again."
	case oserr.InUse:
		return reasonHint(ReasonInUse)
	case oserr.DiskFull:
		return reasonHint(ReasonDiskFull)
	}
	return ""
}

// UnreachableError is a server ot could not connect to at all: no route, a
// name that does not resolve, a refused or silent port. The next request to
// it would fail the same way, so a run stops asking once it has seen one.
type UnreachableError struct {
	// Host is the server, or the proxy when Proxy is set.
	Host  string
	Proxy bool
	Err   error
	// known is set on the copy later requests are answered with.
	known bool
}

func (e *UnreachableError) Error() string {
	what := e.Host
	if e.Proxy {
		what = "the proxy for " + e.Host
	}
	return fmt.Sprintf("%s cannot be reached from this machine (%v)", what, e.Err)
}

func (e *UnreachableError) Unwrap() error { return e.Err }

// ErrorKind is the kind a usage report names for this failure.
func (e *UnreachableError) ErrorKind() string { return "network" }

// Advice says what to do about a server that cannot be reached.
func (e *UnreachableError) Advice() string {
	if e.Proxy {
		return "Check the proxy set in HTTPS_PROXY or HTTP_PROXY, then run the command again."
	}
	return fmt.Sprintf("Check that this machine is online and that a firewall or proxy lets it reach %s, then run the command again.", e.Host)
}

// unreachable turns a failed request into an UnreachableError when the
// connection itself could not be made. Any other failure is returned as it is.
func unreachable(ctx context.Context, requested string, err error) error {
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var op *net.OpError
	var dns *net.DNSError
	proxy := false
	switch {
	case errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect"):
		proxy = op.Op == "proxyconnect"
	case errors.As(err, &dns):
	default:
		return err
	}
	// A download is often redirected; the URL in the error is the one that
	// failed, which is the one to name.
	host := hostOf(requested)
	var ue *url.Error
	if errors.As(err, &ue) {
		if h := hostOf(ue.URL); h != "" {
			host = h
		}
	}
	return &UnreachableError{Host: host, Proxy: proxy, Err: err}
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// netState remembers, for one run of ot, the servers that could not be
// reached. It is shared by every copy of an Env.
type netState struct {
	mu   sync.Mutex
	down map[string]*UnreachableError // by the host that was asked
}

// markDown records that a request to requested ended in e.
func (e *Env) markDown(requested string, ue *UnreachableError) {
	if e.net == nil || ue == nil || ue.known {
		return
	}
	e.net.mu.Lock()
	defer e.net.mu.Unlock()
	if e.net.down == nil {
		e.net.down = map[string]*UnreachableError{}
	}
	if host := hostOf(requested); host != "" && e.net.down[host] == nil {
		known := *ue
		known.known = true
		e.net.down[host] = &known
	}
}

// Down returns the failure a request to rawURL ended in earlier in this
// run, or nil if its server has not been found unreachable.
func (e *Env) Down(rawURL string) *UnreachableError {
	if e.net == nil {
		return nil
	}
	e.net.mu.Lock()
	defer e.net.mu.Unlock()
	return e.net.down[hostOf(rawURL)]
}

// ChecksumError is a download that is not the file the release or the
// manifest says it should be.
type ChecksumError struct{ msg string }

func (e *ChecksumError) Error() string { return e.msg }

// ErrorKind is the kind a usage report names for this failure.
func (e *ChecksumError) ErrorKind() string { return "checksum" }

// kindError gives an error of ot's own wording a kind.
type kindError struct {
	kind string
	err  error
}

func (e *kindError) Error() string     { return e.err.Error() }
func (e *kindError) Unwrap() error     { return e.err }
func (e *kindError) ErrorKind() string { return e.kind }

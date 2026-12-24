package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/otinstaller/otinstaller/internal/telemetry"
)

// noRoute is a network that reaches nothing. It counts what it was asked for.
type noRoute struct{ asked atomic.Int32 }

func (n *noRoute) RoundTrip(*http.Request) (*http.Response, error) {
	n.asked.Add(1)
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}
}

// offline gives a no route to GitHub and no uv of its own.
func offline(t *testing.T, a *app) *noRoute {
	t.Helper()
	rt := &noRoute{}
	a.env.HTTP = &http.Client{Transport: rt}
	a.env.GitHubURL, a.env.GitHubAPI = "https://github.com", "https://api.github.com"
	a.env.RetryWait = time.Millisecond
	a.env.LookPath = func(name string) (string, error) { return "", exec.ErrNotFound }
	a.env.EnsureUV = a.ensureUV
	return rt
}

func installs(events []telemetry.Event) (out []telemetry.Event) {
	for _, e := range events {
		if e.Event == telemetry.EvToolInstall {
			out = append(out, e)
		}
	}
	return out
}

// What 0.6.0 did on a machine with no route to GitHub: it tried all of the
// tools, tried to install uv once for each Python tool, and reported every
// one of those failures.
func TestNoRouteToGitHubIsFoundOnceAndReportedOnce(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	rt := offline(t, a)
	waiting := reporting(t, a)

	err := runInstall(t, a, "", "acme", "gitleaks", "holehe", "crosslinked", "recon-ng", "dnsx")
	var exit *exitError
	if !errors.As(err, &exit) || exit.cause != nil {
		t.Fatalf("err = %#v; want an exit status and no second cause", err)
	}
	if got := rt.asked.Load(); got != 3 {
		t.Errorf("%d requests were sent; want the 3 tries of the first download and no more", got)
	}
	got := installs(waiting())
	if len(got) != 1 {
		t.Fatalf("%d installs were reported; want the one that found the fault: %+v", len(got), got)
	}
	e := got[0]
	if e.Tool != "(local)" || e.Status != telemetry.StFailed || e.ErrorType != "network" ||
		!strings.HasPrefix(e.ErrorChain, "*backend.UnreachableError>*url.Error>*net.OpError") || !strings.HasSuffix(e.ErrorChain, "errno:"+errno(syscall.EHOSTUNREACH)) {
		t.Errorf("the failure was reported as %+v", e)
	}
	if a.st.Get("uv") != nil || a.uvFailed == nil {
		t.Error("uv was not found to be out of reach")
	}

	// The command does not report the same cause a second time.
	a.finishUsage(command("install"), err, time.Now())
	for _, e := range waiting() {
		if e.Event == telemetry.EvCommand && (e.Status != telemetry.StExit || e.ErrorType != "") {
			t.Errorf("the command was reported as %+v", e)
		}
	}
}

func errno(e syscall.Errno) string {
	return strings.TrimPrefix(telemetry.ErrorChain(e), "errno:")
}

// uv is asked for by every Python tool. One failure to install it is one
// failure, however many tools wanted it.
func TestUVIsInstalledOncePerRun(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	rt := offline(t, a)
	waiting := reporting(t, a)

	err := runInstall(t, a, "", "holehe", "crosslinked", "h8mail")
	var exit *exitError
	if !errors.As(err, &exit) || exit.cause != nil {
		t.Fatalf("err = %#v", err)
	}
	if got := rt.asked.Load(); got != 3 {
		t.Errorf("%d requests were sent for uv; want 3", got)
	}
	got := installs(waiting())
	if len(got) != 1 || got[0].Tool != "uv" || got[0].ErrorType != "network" {
		t.Errorf("reported %+v; want the one failed install of uv", got)
	}
}

// What a machine does whose uv cannot reach the package index: every
// Python tool fails the same way, so the first failure is the only one.
func TestAUVThatCannotConnectIsNotRunForEveryTool(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	waiting := reporting(t, a)
	a.env.EnsureUV = func(context.Context) (string, error) { return "uv", nil }
	runs := 0
	a.env.RunQuiet = func(context.Context, []string, string, ...string) (string, error) {
		runs++
		return "error: Request failed after 3 retries\n  cause: Failed to fetch: https://pypi.org/simple/holehe/\n  cause: tcp connect error\n  cause: No route to host (os error 113)", &exec.ExitError{}
	}

	err := runInstall(t, a, "", "holehe", "crosslinked", "acme", "h8mail")
	var exit *exitError
	if !errors.As(err, &exit) || exit.cause != nil {
		t.Fatalf("err = %#v", err)
	}
	if runs != 1 {
		t.Errorf("uv was run %d times; want 1", runs)
	}
	// acme does not need uv, and GitHub answers: it is still installed.
	if a.st.Get("acme") == nil {
		t.Error("a tool that does not need uv was left out")
	}
	var failed []telemetry.Event
	for _, e := range installs(waiting()) {
		if e.Status == telemetry.StFailed {
			failed = append(failed, e)
		}
	}
	if len(failed) != 1 || failed[0].Tool != "holehe" || failed[0].ErrorType != "network" ||
		failed[0].ErrorChain != "*backend.CommandError:uv-tool-install>*exec.ExitError:-1" {
		t.Errorf("reported %+v", failed)
	}
	if data, _ := json.Marshal(failed); strings.Contains(string(data), "pypi") || strings.Contains(string(data), "route") {
		t.Errorf("what uv printed was reported: %s", data)
	}
}

// A build that failed is one tool's fault, not the network's: the next
// tool is tried.
func TestAFailedBuildDoesNotStopTheOthers(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	waiting := reporting(t, a)
	a.env.EnsureUV = func(context.Context) (string, error) { return "uv", nil }
	runs := 0
	a.env.RunQuiet = func(context.Context, []string, string, ...string) (string, error) {
		runs++
		return "Downloading numpy (12.1MiB)\n  x Failed to build `pandas==2.3.3`", &exec.ExitError{}
	}
	err := runInstall(t, a, "", "sherlock", "holehe")
	if err == nil || runs != 3 {
		t.Fatalf("err = %v after %d runs of uv; want sherlock tried on its own Python, and the other on uv's choice and then on 3.13", err, runs)
	}
	got := installs(waiting())
	if len(got) != 2 || got[0].ErrorType != "build_failed" || got[1].ErrorType != "build_failed" {
		t.Errorf("reported %+v; want two failed builds, neither called a network failure", got)
	}
}

// 0.6.0 reported "ot install failed" and nothing else when no install had
// an event of its own, as for names ot does not know.
func TestAnInstallThatFailsAlwaysHasACause(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	waiting := reporting(t, a)

	for _, args := range [][]string{{"no-such-tool"}, {"no-such-tool", "nor-this-one"}, {"acme", "no-such-tool"}} {
		err := runInstall(t, a, "", args...)
		a.finishUsage(command("install"), err, time.Now())
		var cmd *telemetry.Event
		events := waiting()
		for i, e := range events {
			if e.Event == telemetry.EvCommand {
				cmd = &events[i]
			}
		}
		if cmd == nil || cmd.Status != telemetry.StFailed || cmd.ErrorType != "validation" {
			t.Errorf("ot install %s was reported as %+v; want failed, and why", strings.Join(args, " "), cmd)
		}
	}

	// The user's own mistakes are named as theirs.
	for _, args := range [][]string{{"--category", "nothing-like-this"}, {"acme@"}, {"acme", "sherlock", "--version", "1"}} {
		err := runInstall(t, a, "", args...)
		if got := telemetry.Kind(err); got != "usage" {
			t.Errorf("ot install %s: kind %q; want usage (%v)", strings.Join(args, " "), got, err)
		}
	}
	a.env.Interactive = false
	if _, err := a.pickTools(); telemetry.Kind(err) != "usage" {
		t.Errorf("ot install with no names and no terminal: kind %q", telemetry.Kind(err))
	}
}

func TestScanMistakesAreTheUsersAndNotFaults(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	a.env.Interactive = false
	for _, args := range [][]string{
		{},
		{"username"},
		{"john doe"},
		{"email", "not-an-address"},
		{"johndoe", "--tools", "no-such-tool"},
		{"johndoe", "-o", "report.xyz"},
		{"johndoe", "--file", "no-such-file.txt"},
	} {
		cmd := a.scanCmd()
		cmd.SetArgs(args)
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		err := cmd.ExecuteContext(context.Background())
		if got := telemetry.Kind(err); got != "usage" {
			t.Errorf("ot scan %s: kind %q; want usage (%v)", strings.Join(args, " "), got, err)
		}
	}
	// Nothing installed, and nobody to ask.
	cmd := a.scanCmd()
	cmd.SetArgs([]string{"johndoe"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	if err := cmd.ExecuteContext(context.Background()); telemetry.Kind(err) != "not_installed" {
		t.Errorf("a scan with no tool installed: kind %q (%v)", telemetry.Kind(err), err)
	}
}

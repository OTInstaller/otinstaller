package backend

import (
	"context"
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

	"github.com/otinstaller/otinstaller/internal/registry"
)

// What uv 0.13 printed for each of these failures, cut down to the lines
// that tell them apart.
func TestUVReason(t *testing.T) {
	for _, c := range []struct {
		name, out, want string
		unreachable     bool
	}{
		{"no route to the package index", `error: Request failed after 3 retries in 19.4s
  cause: Failed to fetch: https://pypi.org/simple/crosslinked/
  cause: error sending request for url (https://pypi.org/simple/crosslinked/)
  cause: client error (Connect)
  cause: tcp connect error
  cause: No route to host (os error 113)`, ReasonNetwork, true},
		{"Python could not be downloaded", `error: Request failed after 3 retries in 24.1s
  cause: Failed to download ` + "`https://github.com/astral-sh/python-build-standalone/releases/download/20261009/cpython-3.11.tar.gz`" + `
  cause: client error (Connect)`, ReasonNetwork, true},
		{"a download that broke off", "error: Failed to download `numpy==2.5.5`\n  cause: connection reset by peer", ReasonNetwork, false},
		{"an inspected connection", "error: Failed to fetch: `https://pypi.org/simple/holehe/`\n  cause: invalid peer certificate: UnknownIssuer", ReasonTLS, true},
		{"no Python", "error: No interpreter found for Python 3.10 in managed installations, search path, or registry", ReasonPythonMissing, false},
		// uv says "Downloading numpy" before it starts to compile pandas: the
		// download worked, and the build is what failed.
		{"a package that had to be compiled", "Downloading numpy (12.1MiB)\n   Building pandas==2.3.3\n  x Failed to build `pandas==2.3.3`\n  The build backend returned an error", ReasonBuildFailed, false},
		// From Windows on ARM with no compiler: Python could not clean up after
		// the build, which is not why it failed.
		{"a failed build that also left files in use", "error: Failed to build `pandas==2.3.3`\n  cause: The build backend returned an error\n  PermissionError: [WinError 32] The process cannot access the file because it is being used by another process", ReasonBuildFailed, false},
		{"versions that do not fit", "error: No solution found when resolving dependencies\n  cause: Because there is no version of crosslinked==99.0", ReasonUnsatisfiable, false},
		{"another uv than ot expects", "error: unexpected argument '--with' found\n\nUsage: uv tool install <PACKAGE>", ReasonUVUsage, false},
		{"the tool is running", "error: failed to remove file `sherlock.exe`: The process cannot access the file because it is being used by another process. (os error 32)", ReasonInUse, false},
		{"a full disk", "error: failed to write: No space left on device (os error 28)", ReasonDiskFull, false},
		{"a directory that is someone else's", "error: failed to create directory `/root/.cache/uv`: Permission denied (os error 13)", ReasonPermission, false},
		{"anything else", "error: something uv has not said before", ReasonSubprocess, false},
		{"nothing at all", "", ReasonSubprocess, false},
	} {
		got, unreachable := uvReason(c.out)
		if got != c.want || unreachable != c.unreachable {
			t.Errorf("%s: uvReason = %q, %v; want %q, %v", c.name, got, unreachable, c.want, c.unreachable)
		}
	}
}

func TestAFailedUVSaysWhyInPlainWords(t *testing.T) {
	env, _ := fakeEnv(t, "linux")
	env.EnsureUV = func(context.Context) (string, error) { return "/opt/uv", nil }
	env.RunQuiet = func(context.Context, []string, string, ...string) (string, error) {
		return "error: No interpreter found for Python 3.12 in managed installations or search path", &exec.ExitError{}
	}
	m := &registry.Method{Method: registry.UV, Package: "x", Bin: "x", Python: "3.12"}
	_, err := (&uv{env}).Install(context.Background(), &registry.Tool{Name: "x"}, m, "1")
	var ce *CommandError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v; want a CommandError", err)
	}
	if ce.Step != "uv-tool-install" || ce.ErrorKind() != ReasonPythonMissing {
		t.Errorf("step %q, kind %q", ce.Step, ce.ErrorKind())
	}
	for _, want := range []string{"uv tool install x==1 failed", "No interpreter found", "found no Python"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the message lacks %q:\n%v", want, err)
		}
	}

	// Ctrl-C ends uv with an error too; that is not a failure of uv's.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = (&uv{env}).Install(ctx, &registry.Tool{Name: "x"}, m, "1")
	if !errors.As(err, &ce) || ce.Reason != ReasonCancelled {
		t.Errorf("an interrupted install: %v", err)
	}
}

// noRoute is a network that reaches nothing, as a machine with no route to
// GitHub has. It counts what it was asked for.
type noRoute struct{ asked atomic.Int32 }

func (n *noRoute) RoundTrip(*http.Request) (*http.Response, error) {
	n.asked.Add(1)
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}
}

func TestAServerThatCannotBeReachedIsAskedOnce(t *testing.T) {
	t.Setenv("OT_HOME", t.TempDir())
	env := NewEnv()
	rt := &noRoute{}
	env.HTTP = &http.Client{Transport: rt}
	env.OS, env.Arch = "linux", "amd64"
	env.RetryWait = time.Millisecond
	g := &github{env}

	_, err := g.Install(context.Background(), tool, method, "1.2.3")
	var down *UnreachableError
	if !errors.As(err, &down) || down.Host != "github.com" || down.ErrorKind() != "network" {
		t.Fatalf("err = %v; want github.com named as unreachable", err)
	}
	if !errors.Is(err, syscall.EHOSTUNREACH) {
		t.Errorf("the cause was lost: %v", err)
	}
	if rt.asked.Load() != attempts {
		t.Errorf("the first request was sent %d times; want %d", rt.asked.Load(), attempts)
	}
	if env.Down("https://github.com/other/repo") == nil {
		t.Fatal("github.com was not remembered as unreachable")
	}
	// The same server again: no request, and no waiting between tries.
	if _, err := g.Install(context.Background(), tool, method, "1.2.3"); !errors.As(err, &down) {
		t.Fatalf("second install: %v", err)
	}
	if rt.asked.Load() != attempts {
		t.Errorf("a server known to be unreachable was asked again (%d requests in all)", rt.asked.Load())
	}
	// Another server is still asked.
	if env.Down("https://pypi.org/simple/") != nil {
		t.Error("pypi.org is taken to be unreachable because github.com is")
	}
	// A copy of the Env, as a scan makes, remembers with the original.
	copied := *env
	if copied.Down("https://github.com/") == nil {
		t.Error("a copy of the Env forgot what could not be reached")
	}
}

func TestAnAnswerIsNotUnreachable(t *testing.T) {
	archive := zipOf(t, map[string]string{"tool": "#!/bin/sh\n"})
	env, _ := flaky(t, archive, 99, overloaded)
	_, err := (&github{env}).Install(context.Background(), tool, method, "1.2.3")
	var down *UnreachableError
	if err == nil || errors.As(err, &down) {
		t.Fatalf("a busy server was taken to be unreachable: %v", err)
	}
	if env.Down(env.GitHubURL) != nil {
		t.Error("a busy server was remembered as unreachable")
	}
}

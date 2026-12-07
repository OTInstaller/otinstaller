// Package backend implements the ways ot can install and run a tool:
// release archives from GitHub, Python packages through uv, Docker images
// and system packages.
package backend

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/state"
)

// Backend installs, removes and runs tools for one install method.
type Backend interface {
	// Install installs one version of a tool and describes the result.
	Install(ctx context.Context, t *registry.Tool, m *registry.Method, version string) (*state.Installed, error)
	// Remove undoes Install.
	Remove(ctx context.Context, inst *state.Installed) error
	// Command builds the process that runs the tool with args.
	Command(inst *state.Installed, args []string) (*exec.Cmd, error)
	// Latest returns the newest upstream version, or "" when the method has
	// no notion of one (system packages, Docker).
	Latest(ctx context.Context, m *registry.Method) (string, error)
}

// Env is everything a backend needs from its surroundings. Tests replace
// the fields that reach outside the process.
type Env struct {
	OS, Arch string

	HTTP *http.Client
	// RetryWait is the pause before a failed download is tried again; it
	// doubles each time. Tests shorten it.
	RetryWait   time.Duration
	GitHubURL   string // release downloads
	GitHubAPI   string // latest-release lookups
	PyPIURL     string
	GitHubToken string

	Stderr io.Writer
	// Yes skips confirmation prompts.
	Yes bool
	// Interactive is true when a prompt can be answered.
	Interactive bool
	Confirm     func(question string) (bool, error)
	// Progress, when set, is called as a download advances.
	Progress func(label string, done, total int64)
	// ShimDir is skipped when looking tools up on PATH, so a shim never
	// resolves to itself.
	ShimDir string
	// SavedPath returns the directories of the PATH the system keeps for
	// new terminals. Only Windows has one worth asking for.
	SavedPath func() []string
	// EnsureUV returns the path of a uv executable, installing uv if needed.
	EnsureUV func(ctx context.Context) (string, error)

	// Spin, when set, shows that a quiet step is in progress and returns the
	// function that clears it.
	Spin func(label string) (stop func())

	// LookPath and Run are exec.LookPath and a streamed command run.
	// RunQuiet runs a command and returns its output instead of showing it.
	LookPath func(name string) (string, error)
	Run      func(ctx context.Context, env []string, name string, args ...string) error
	RunQuiet func(ctx context.Context, env []string, name string, args ...string) (string, error)

	// net remembers the servers this run could not reach; see errors.go.
	net *netState
}

// NewEnv returns the Env for the real machine.
func NewEnv() *Env {
	e := &Env{
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		HTTP:        NewHTTPClient(),
		RetryWait:   time.Second,
		GitHubURL:   "https://github.com",
		GitHubAPI:   "https://api.github.com",
		PyPIURL:     "https://pypi.org",
		GitHubToken: os.Getenv("GITHUB_TOKEN"),
		Stderr:      os.Stderr,
		net:         &netState{},
	}
	e.LookPath = e.lookPath
	e.SavedPath = savedPathDirs
	e.Run = func(ctx context.Context, env []string, name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = append(os.Environ(), env...)
		cmd.Stdin = os.Stdin
		// Installer chatter goes to stderr so stdout stays machine-readable.
		cmd.Stdout = e.Stderr
		cmd.Stderr = e.Stderr
		return cmd.Run()
	}
	e.RunQuiet = func(ctx context.Context, env []string, name string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	return e
}

// NewHTTPClient returns a client that gives up on a server that does not
// answer. There is no limit on the whole request: a large archive on a slow
// line may take minutes, and the caller's context bounds it.
func NewHTTPClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}}
}

// spin starts the progress indicator, if there is one.
func (e *Env) spin(label string) func() {
	if e.Spin == nil {
		return func() {}
	}
	return e.Spin(label)
}

// indent sets command output off from ot's own messages.
func indent(s string) string {
	return "    " + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n    ")
}

// lookPath is exec.LookPath that ignores ot's own shim directory. On
// Windows it also looks where a new terminal would: an installer adds its
// directory to the PATH that Windows keeps, which the terminal ot was
// started from never sees, so a tool installed a moment ago would otherwise
// be "not found" until the user opened another terminal.
func (e *Env) lookPath(name string) (string, error) {
	dirs := filepath.SplitList(os.Getenv("PATH"))
	if e.OS == "windows" && e.SavedPath != nil {
		if p, err := e.lookIn(name, dirs); err == nil {
			return p, nil
		}
		dirs = e.SavedPath()
	}
	return e.lookIn(name, dirs)
}

// lookIn finds an executable in dirs, skipping the shim directory.
func (e *Env) lookIn(name string, dirs []string) (string, error) {
	shim := ""
	if e.ShimDir != "" {
		shim = filepath.Clean(e.ShimDir)
	}
	var kept []string
	for _, dir := range dirs {
		if dir == "" || (shim != "" && samePath(filepath.Clean(dir), shim)) {
			continue
		}
		kept = append(kept, dir)
	}
	exts := []string{""}
	if e.OS == "windows" {
		exts = strings.Split(strings.ToLower(os.Getenv("PATHEXT")), ";")
		if len(exts) < 2 {
			exts = []string{".com", ".exe", ".bat", ".cmd"}
		}
	}
	for _, dir := range kept {
		for _, ext := range exts {
			p := filepath.Join(dir, name+ext)
			fi, err := os.Stat(p)
			if err != nil || fi.IsDir() {
				continue
			}
			// Off Windows, a file that cannot be run is not the tool.
			if runtime.GOOS != "windows" && fi.Mode()&0o111 == 0 {
				continue
			}
			return p, nil
		}
	}
	return "", fmt.Errorf("%s: %w", name, exec.ErrNotFound)
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// For returns the backend for an install method.
func For(method string, env *Env) (Backend, error) {
	switch method {
	case registry.GitHub:
		return &github{env}, nil
	case registry.UV:
		return &uv{env}, nil
	case registry.Docker:
		return &docker{env}, nil
	case registry.System:
		return &system{env}, nil
	case registry.Source:
		return &source{env}, nil
	}
	return nil, fmt.Errorf("unknown install method %q", method)
}

// exe adds the Windows executable suffix.
func (e *Env) exe(name string) string {
	if e.OS == "windows" {
		return name + ".exe"
	}
	return name
}

func (e *Env) logf(format string, args ...any) {
	fmt.Fprintf(e.Stderr, "  "+format+"\n", args...)
}

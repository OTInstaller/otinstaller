package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/state"
)

// uv installs Python tools, each in its own virtual environment under ot's
// home, so they never touch the system Python or the user's own uv tools.
type uv struct{ env *Env }

// uvEnv points uv at ot's private tool and bin directories.
func uvEnv() []string {
	return []string{
		"UV_TOOL_DIR=" + paths.UVTools(),
		"UV_TOOL_BIN_DIR=" + paths.UVBin(),
	}
}

func (u *uv) Install(ctx context.Context, t *registry.Tool, m *registry.Method, version string) (*state.Installed, error) {
	if u.env.EnsureUV == nil {
		return nil, errors.New("uv is not available")
	}
	uvBin, err := u.env.EnsureUV(ctx)
	if err != nil {
		return nil, err
	}
	spec := m.Package + "==" + version
	if m.Spec != "" {
		spec = registry.Expand(m.Spec, version)
	}
	// --force lets a reinstall or upgrade replace the existing environment.
	args := []string{"tool", "install", "--force", spec}
	for _, w := range m.With {
		args = append(args, "--with", w)
	}
	var failed *CommandError
	for i, python := range u.pythons(m) {
		run := args
		if python != "" {
			run = append(append([]string{}, args...), "--python", python)
		}
		if i > 0 {
			u.env.logf("a package has no ready-made build for this Python; trying %s", python)
		}
		// uv's own log is a long package list, so it is shown only on failure.
		stop := u.env.spin("resolving and installing Python packages")
		out, err := u.env.runUV(ctx, uvEnv(), uvBin, run...)
		stop()
		if failed = nil; err == nil {
			break
		}
		failed = commandError(ctx, "uv-tool-install", "uv tool install "+spec, out, err)
		if failed.Reason != ReasonBuildFailed {
			break
		}
	}
	if failed != nil {
		return nil, failed
	}
	bin := filepath.Join(paths.UVBin(), u.env.exe(m.Bin))
	if _, err := os.Stat(bin); err != nil {
		return nil, fmt.Errorf("uv installed %s but did not create %s", m.Package, bin)
	}
	return &state.Installed{
		Name:    t.Name,
		Version: version,
		Method:  registry.UV,
		Bin:     bin,
		Package: m.Package,
	}, nil
}

// readyPython is a Python nearly every package has a ready-made build for.
const readyPython = "3.13"

// oneVersion is a Python named by its version alone, such as "3.12".
var oneVersion = regexp.MustCompile(`^3\.[0-9]+$`)

// pythons lists the Pythons to install a tool on, "" for uv's own choice.
// The ones after the first are for when a package had to be compiled and
// that failed: a new Python is out months before every package is built
// for it, and few packages are built for Windows on ARM, which also runs
// programs for x86-64.
func (u *uv) pythons(m *registry.Method) []string {
	list := []string{m.Python}
	version := m.Python
	if version == "" {
		if os.Getenv("UV_PYTHON") != "" {
			return list // the user chose
		}
		version = readyPython
		list = append(list, version)
	}
	if u.env.OS == "windows" && u.env.Arch == "arm64" && oneVersion.MatchString(version) {
		list = append(list, "cpython-"+version+"-windows-x86_64-none")
	}
	return list
}

// sparing makes uv do one thing at a time and copy files where it would
// link them: less memory, and fewer of the system's rarer calls.
var sparing = []string{"UV_CONCURRENT_DOWNLOADS=1", "UV_CONCURRENT_BUILDS=1", "UV_CONCURRENT_INSTALLS=1", "UV_LINK_MODE=copy"}

// runUV runs uv, and once more with less at a time if the system killed it.
func (e *Env) runUV(ctx context.Context, env []string, uvBin string, args ...string) (string, error) {
	out, err := e.RunQuiet(ctx, env, uvBin, args...)
	if err != nil && commandError(ctx, "", "", out, err).Reason == ReasonKilled {
		e.logf("the system stopped uv; trying again with less at a time")
		return e.RunQuiet(ctx, append(append([]string{}, env...), sparing...), uvBin, args...)
	}
	return out, err
}

func (u *uv) Remove(ctx context.Context, inst *state.Installed) error {
	uvBin, err := u.env.EnsureUV(ctx)
	if err != nil {
		return err
	}
	if out, err := u.env.RunQuiet(ctx, uvEnv(), uvBin, "tool", "uninstall", inst.Package); err != nil {
		return commandError(ctx, "uv-tool-uninstall", "uv tool uninstall "+inst.Package, out, err)
	}
	return nil
}

func (u *uv) Command(inst *state.Installed, args []string) (*exec.Cmd, error) {
	if _, err := os.Stat(inst.Bin); err != nil {
		return nil, fmt.Errorf("%s is missing; run `ot install %s --force`", inst.Bin, inst.Name)
	}
	return exec.Command(inst.Bin, args...), nil
}

// Latest asks PyPI, or GitHub for tools installed from a git repository.
func (u *uv) Latest(ctx context.Context, m *registry.Method) (string, error) {
	if m.Repo != "" {
		return (&github{u.env}).latestRelease(ctx, m.Repo, m.TagPrefix)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := (&github{u.env}).get(ctx, fmt.Sprintf("%s/pypi/%s/json", u.env.PyPIURL, m.Package))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var doc struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return "", err
	}
	if doc.Info.Version == "" {
		return "", fmt.Errorf("PyPI returned no version for %s", m.Package)
	}
	return doc.Info.Version, nil
}

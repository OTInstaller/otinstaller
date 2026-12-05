package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	if m.Python != "" {
		args = append(args, "--python", m.Python)
	}
	// uv's own log is a long package list, so it is shown only on failure.
	stop := u.env.spin("resolving and installing Python packages")
	out, err := u.env.RunQuiet(ctx, uvEnv(), uvBin, args...)
	stop()
	if err != nil {
		return nil, fmt.Errorf("uv tool install %s failed (%w):\n%s", spec, err, indent(out))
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

func (u *uv) Remove(ctx context.Context, inst *state.Installed) error {
	uvBin, err := u.env.EnsureUV(ctx)
	if err != nil {
		return err
	}
	if out, err := u.env.RunQuiet(ctx, uvEnv(), uvBin, "tool", "uninstall", inst.Package); err != nil {
		return fmt.Errorf("uv tool uninstall %s failed (%w):\n%s", inst.Package, err, indent(out))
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

package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/state"
)

// source installs a Python tool that is published only as source code: a
// tagged GitHub archive with a requirements file and a script to run, not a
// package uv can install. The archive is checked against a hash pinned in
// the manifest, unpacked under ot's home, and given its own virtual
// environment.
type source struct{ env *Env }

// SourceURL is where the source archive of a tag is downloaded from.
func SourceURL(githubURL string, m *registry.Method, version string) string {
	return fmt.Sprintf("%s/%s/archive/refs/tags/%s%s.tar.gz", githubURL, m.Repo, m.TagPrefix, version)
}

// venvPython is the interpreter inside a virtual environment.
func (s *source) venvPython(venv string) string {
	if s.env.OS == "windows" {
		return filepath.Join(venv, "Scripts", "python.exe")
	}
	return filepath.Join(venv, "bin", "python")
}

func (s *source) Install(ctx context.Context, t *registry.Tool, m *registry.Method, version string) (*state.Installed, error) {
	// A tag's archive has no checksum file, so only the pinned version,
	// whose hash is in the manifest, can be verified.
	if version != m.Version {
		return nil, fmt.Errorf("%s is installed from source, and ot can only verify the pinned version %s", t.Name, m.Version)
	}
	if s.env.EnsureUV == nil {
		return nil, errors.New("uv is not available")
	}
	uvBin, err := s.env.EnsureUV(ctx)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(paths.Cache(), 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(paths.Cache(), "src-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	g := &github{s.env}
	label := fmt.Sprintf("%s-%s.tar.gz", t.Name, version)
	archive := filepath.Join(tmp, label)
	got, err := g.download(ctx, SourceURL(s.env.GitHubURL, m, version), archive, label)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(got, m.SourceSHA256) {
		return nil, &ChecksumError{fmt.Sprintf("checksum mismatch for %s: the manifest pins %s, the download is %s; nothing was installed", label, m.SourceSHA256, got)}
	}

	dest := paths.ToolDir(t.Name, version)
	staging := dest + ".staging"
	if err := os.RemoveAll(staging); err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging)
	if err := extract(archive, staging, ""); err != nil {
		return nil, fmt.Errorf("unpacking %s: %w", label, err)
	}
	// GitHub puts everything in one top-level folder named after the tag.
	root, err := singleDir(staging)
	if err != nil {
		return nil, fmt.Errorf("unpacking %s: %w", label, err)
	}
	for _, need := range []string{m.Entry, m.RequirementsFile()} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(need))); err != nil {
			return nil, fmt.Errorf("the %s source has no %s", t.Name, need)
		}
	}
	if err := os.RemoveAll(dest); err != nil {
		return nil, fmt.Errorf("replacing the existing install (is %s running?): %w", t.Name, err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return nil, err
	}
	// The environment is made after the move: a virtual environment holds
	// its own path and does not survive being moved.
	if err := renameRetry(root, dest); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(dest)
		}
	}()

	venv := filepath.Join(dest, ".venv")
	python := s.venvPython(venv)
	stop := s.env.spin("resolving and installing Python packages")
	args := []string{"venv", "--quiet", venv}
	if m.Python != "" {
		args = append(args, "--python", m.Python)
	}
	step := "uv-venv"
	out, err := s.env.RunQuiet(ctx, nil, uvBin, args...)
	if err == nil {
		step = "uv-pip-install"
		args = []string{"pip", "install", "--quiet", "--compile-bytecode", "--python", python, "-r", filepath.Join(dest, filepath.FromSlash(m.RequirementsFile()))}
		if len(m.BuildConstraints) > 0 {
			bc := filepath.Join(tmp, "build-constraints.txt")
			if err = os.WriteFile(bc, []byte(strings.Join(m.BuildConstraints, "\n")+"\n"), 0o644); err == nil {
				args = append(args, "--build-constraint", bc)
			}
		}
		args = append(args, m.With...)
		if err != nil {
			stop()
			return nil, err
		}
		out, err = s.env.RunQuiet(ctx, nil, uvBin, args...)
	}
	stop()
	if err != nil {
		return nil, commandError(ctx, step, "setting up the Python environment for "+t.Name, out, err)
	}
	if _, err := os.Stat(python); err != nil {
		return nil, fmt.Errorf("uv did not create %s", python)
	}
	ok = true
	return &state.Installed{
		Name:    t.Name,
		Version: version,
		Method:  registry.Source,
		Bin:     python,
		Entry:   filepath.Join(dest, filepath.FromSlash(m.Entry)),
		Dir:     dest,
	}, nil
}

// singleDir returns the one folder inside dir.
func singleDir(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	if len(entries) != 1 || !entries[0].IsDir() {
		return "", errors.New("the archive does not hold a single top-level folder")
	}
	return filepath.Join(dir, entries[0].Name()), nil
}

func (s *source) Remove(ctx context.Context, inst *state.Installed) error {
	return (&github{s.env}).Remove(ctx, inst)
}

func (s *source) Command(inst *state.Installed, args []string) (*exec.Cmd, error) {
	for _, p := range []string{inst.Bin, inst.Entry} {
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("%s is missing; run `ot install %s --force`", p, inst.Name)
		}
	}
	return exec.Command(inst.Bin, append([]string{inst.Entry}, args...)...), nil
}

// Latest is the newest release, or for a project that publishes only tags,
// the newest tag.
func (s *source) Latest(ctx context.Context, m *registry.Method) (string, error) {
	g := &github{s.env}
	v, err := g.latestRelease(ctx, m.Repo, m.TagPrefix)
	if err == nil {
		return v, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, terr := g.get(ctx, fmt.Sprintf("%s/repos/%s/tags?per_page=1", s.env.GitHubAPI, m.Repo))
	if terr != nil {
		return "", err
	}
	defer resp.Body.Close()
	var tags []struct {
		Name string `json:"name"`
	}
	if jerr := json.NewDecoder(resp.Body).Decode(&tags); jerr != nil || len(tags) == 0 || !strings.HasPrefix(tags[0].Name, m.TagPrefix) {
		return "", err
	}
	return strings.TrimPrefix(tags[0].Name, m.TagPrefix), nil
}

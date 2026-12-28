package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/state"
)

// system installs a tool with the operating system's package manager. If
// the tool is already on PATH it is adopted as it is.
type system struct{ env *Env }

// SystemVersion is recorded for system packages: the package manager, not
// ot, decides which version is installed.
const SystemVersion = "system"

// managerExe maps a manifest's package-manager key to its executable.
var managerExe = map[string]string{"apt": "apt-get"}

// installCommand is the command line that installs pkg with mgr.
func installCommand(mgr, pkg string) []string {
	switch mgr {
	case "winget":
		// Every winget id in the manifests is one of winget's own source. Without
		// --source, winget also asks the Microsoft Store, and an error there (a
		// proxy or antivirus that inspects TLS breaks its pinned certificate,
		// 0x8A15005E) fails the whole command.
		return []string{"winget", "install", "--id", pkg, "-e", "--source", "winget", "--accept-source-agreements", "--accept-package-agreements"}
	case "scoop":
		return []string{"scoop", "install", pkg}
	case "choco":
		return []string{"choco", "install", pkg, "-y"}
	case "brew":
		return []string{"brew", "install", pkg}
	case "apt":
		return []string{"sudo", "apt-get", "install", "-y", pkg}
	case "dnf":
		return []string{"sudo", "dnf", "install", "-y", pkg}
	case "pacman":
		return []string{"sudo", "pacman", "-S", "--noconfirm", pkg}
	case "apk":
		return []string{"sudo", "apk", "add", pkg}
	}
	return nil
}

// manager picks the first package manager that is both listed in the
// manifest and present on this machine.
func (s *system) manager(m *registry.Method) (mgr, pkg string, err error) {
	var tried []string
	for _, name := range registry.ManagersFor(s.env.OS) {
		if m.Packages[name] == "" {
			continue
		}
		exe := name
		if e, ok := managerExe[name]; ok {
			exe = e
		}
		tried = append(tried, exe)
		if _, err := s.env.LookPath(exe); err == nil {
			return name, m.Packages[name], nil
		}
	}
	return "", "", fmt.Errorf("no supported package manager found (looked for %s)", strings.Join(tried, ", "))
}

// inDirs finds the tool's program in the directories its manifest names,
// for a package that installs without touching PATH.
func (s *system) inDirs(m *registry.Method) string {
	for _, dir := range m.Dirs {
		p := filepath.Join(os.ExpandEnv(dir), s.env.exe(m.Bin))
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return ""
}

func (s *system) Install(ctx context.Context, t *registry.Tool, m *registry.Method, _ string) (*state.Installed, error) {
	inst := &state.Installed{Name: t.Name, Version: SystemVersion, Method: registry.System, Bin: m.Bin}
	if p, err := s.env.LookPath(m.Bin); err == nil {
		s.env.logf("found %s already installed at %s", m.Bin, p)
		return inst, nil
	}
	if p := s.inDirs(m); p != "" {
		s.env.logf("found %s already installed at %s", m.Bin, p)
		inst.Bin = p
		return inst, nil
	}
	mgr, pkg, err := s.manager(m)
	if err != nil {
		msg := fmt.Errorf("%s is not installed and %w", t.Name, err)
		if t.Homepage != "" {
			msg = fmt.Errorf("%w. Install it yourself (%s) and run this again: ot uses the copy it finds", msg, t.Homepage)
		}
		return nil, &kindError{"not_installed", msg}
	}
	inst.Package = pkg
	argv := installCommand(mgr, pkg)
	line := strings.Join(argv, " ")
	if !s.env.Yes {
		if !s.env.Interactive {
			return nil, &kindError{"usage", fmt.Errorf("%s is installed system-wide with:\n\n    %s\n\nRun that yourself, or re-run with --yes to let ot run it", t.Name, line)}
		}
		ok, err := s.env.Confirm(fmt.Sprintf("%s is installed system-wide. Run `%s`?", t.Name, line))
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &kindError{"cancelled", errors.New("cancelled")}
		}
	}
	s.env.logf("running %s", line)
	if err := s.env.Run(ctx, nil, argv[0], argv[1:]...); err != nil {
		return nil, s.failed(ctx, mgr, line, err)
	}
	if _, err := s.env.LookPath(m.Bin); err != nil {
		if p := s.inDirs(m); p != "" {
			// Not on PATH and never will be: remember where the package put it.
			inst.Bin = p
		} else {
			// Package managers on Windows update PATH for new terminals only.
			s.env.logf("%s was installed but is not on PATH in this terminal; open a new one before `ot run %s`", m.Bin, t.Name)
		}
	}
	return inst, nil
}

// windowsCancelled is ERROR_CANCELLED as an HRESULT (0x800704C7): the user
// cancelled the installer or answered No to the Windows permission prompt.
const windowsCancelled = 0x800704C7

// failed describes a package manager that failed. The user has seen what it
// printed, so only what they may not know is added.
func (s *system) failed(ctx context.Context, mgr, line string, err error) error {
	e := &CommandError{Step: mgr, What: "`" + line + "`", Err: err, Reason: ReasonPackageManager}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		e.Reason = ReasonCancelled
	case !errors.As(err, &exit):
		// It did not start, or not run to its end: err says why.
		return fmt.Errorf("%s: %w", line, err)
	case mgr == "winget" && uint32(exit.ExitCode()) == windowsCancelled:
		e.Reason = ReasonCancelled
		return &advised{e, "It was cancelled, which is also what happens when the Windows prompt for permission is declined. Run the command again and choose Yes."}
	case mgr == "choco":
		return &advised{e, "Chocolatey can install only from a terminal opened with \"Run as administrator\"."}
	case mgr == "apt":
		return &advised{e, "If apt could not find the package, run `sudo apt-get update` first."}
	}
	return e
}

// advised adds a sentence of advice to an error.
type advised struct {
	error
	advice string
}

func (e *advised) Error() string { return e.error.Error() + "\n\n  " + e.advice }
func (e *advised) Unwrap() error { return e.error }

// Remove only forgets the tool. ot does not uninstall system packages: the
// user may depend on them outside ot.
func (s *system) Remove(context.Context, *state.Installed) error { return nil }

func (s *system) Command(inst *state.Installed, args []string) (*exec.Cmd, error) {
	// A full path was recorded for a package that is not on PATH.
	if filepath.IsAbs(inst.Bin) {
		if _, err := os.Stat(inst.Bin); err != nil {
			return nil, fmt.Errorf("%s is missing; run `ot install %s --force`", inst.Bin, inst.Name)
		}
		return exec.Command(inst.Bin, args...), nil
	}
	p, err := s.env.LookPath(inst.Bin)
	if err != nil {
		return nil, fmt.Errorf("%s is not on PATH; if you just installed it, open a new terminal, otherwise run `ot install %s --force`", inst.Bin, inst.Name)
	}
	return exec.Command(p, args...), nil
}

// Latest is not resolved; the package manager owns upgrades.
func (s *system) Latest(context.Context, *registry.Method) (string, error) { return "", nil }

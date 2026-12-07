package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/backend"
	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/selfupdate"
	"github.com/otinstaller/otinstaller/internal/telemetry"
	"github.com/otinstaller/otinstaller/internal/ui"
)

func (a *app) doctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check that ot and the installed tools are working",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.doctor(cmd.Context()) > 0 {
				return &exitError{code: 1}
			}
			return nil
		},
	}
}

// doctor prints a health report and returns the number of failed checks.
func (a *app) doctor(ctx context.Context) (failures int) {
	ok := func(label, detail string) {
		fmt.Printf("  %s %-16s %s\n", ui.OK(), label, ui.Dim(detail))
	}
	warn := func(label, detail string) {
		fmt.Printf("  %s %-16s %s\n", ui.Warn(), label, detail)
	}
	fail := func(label, detail string) {
		failures++
		fmt.Printf("  %s %-16s %s\n", ui.Fail(), label, detail)
	}

	fmt.Println(ui.Bold("Environment"))
	// From what the daily look-up last saw; doctor makes no request of its own for this.
	if latest := selfupdate.ReadCheck(paths.UpdateCheck()).Latest; latest != "" && a.version != devVersion && versionLess(a.version, latest) {
		warn("ot", fmt.Sprintf("%s; %s is available. Run `ot self-update`.", a.version, latest))
	} else {
		ok("ot", a.version)
	}
	ok("platform", a.env.OS+"/"+a.env.Arch)
	switch src, b := a.reg.Origin(), registry.BuiltinSerial(); {
	case src.Serial > 0:
		ok("registry", fmt.Sprintf("published %s; %d tool(s) changed since this release", day(src.Serial), len(src.Changed)))
		if len(src.Skipped) > 0 {
			warn("", fmt.Sprintf("%s need a newer ot. Run `ot self-update`.", strings.Join(src.Skipped, ", ")))
		}
	case b > 0:
		ok("registry", "built into ot, from "+day(b))
	default:
		ok("registry", "built into ot from source")
	}

	home := paths.Home()
	if err := os.MkdirAll(home, 0o755); err != nil {
		fail("ot home", fmt.Sprintf("cannot create %s: %v", home, err))
	} else if f, err := os.CreateTemp(home, ".write-test-*"); err != nil {
		fail("ot home", fmt.Sprintf("%s is not writable: %v", home, err))
	} else {
		f.Close()
		os.Remove(f.Name())
		ok("ot home", home)
	}

	if onPath(paths.Bin()) {
		ok("launchers", paths.Bin()+" is on PATH")
	} else {
		warn("launchers", fmt.Sprintf("%s is not on PATH. Tools still work through `ot run`; add it to call them by name.", paths.Bin()))
	}

	if inst := a.st.Get("uv"); inst != nil {
		ok("uv", inst.Bin)
	} else if p, err := a.env.LookPath("uv"); err == nil {
		ok("uv", p)
	} else {
		warn("uv", "not found. ot installs its own copy the first time a Python tool needs it.")
	}

	if p, err := a.env.LookPath("docker"); err == nil {
		ok("docker", p)
	} else {
		warn("docker", "not found. Only needed for tools installed with --method docker.")
	}

	var mgr string
	for _, m := range registry.ManagersFor(a.env.OS) {
		exe := m
		if m == "apt" {
			exe = "apt-get"
		}
		if _, err := a.env.LookPath(exe); err == nil {
			mgr = m
			break
		}
	}
	if mgr != "" {
		ok("package manager", mgr)
	} else {
		warn("package manager", "none found. Needed only for system tools such as nmap and exiftool.")
	}

	fmt.Printf("\n%s\n", ui.Bold("Installed tools"))
	names := a.st.Names()
	if len(names) == 0 {
		fmt.Printf("  %s\n", ui.Dim("none yet; try `ot install sherlock`"))
	}
	for _, name := range names {
		inst := a.st.Get(name)
		b, err := backend.For(inst.Method, a.env)
		if err != nil {
			fail(name, err.Error())
			continue
		}
		t, known := a.reg.Get(name)
		var versionArgs []string
		if known {
			versionArgs = t.VersionArgs
		}
		// The command, not just its program: a source install runs a script
		// with Python.
		c, err := b.Command(inst, versionArgs)
		if err != nil {
			fail(name, err.Error())
			continue
		}
		// Probing a Docker tool would start a container; finding the image
		// reference is enough.
		if !known || len(t.VersionArgs) == 0 || inst.Method == registry.Docker {
			ok(name, inst.Version+" via "+inst.Method)
			continue
		}
		line, err := probe(ctx, c.Path, c.Args[1:], inst.Version, t.VersionExit)
		if err != nil {
			// An installed tool that no longer starts is what a broken pin
			// or a changed dependency looks like from here.
			if a.usage != nil {
				e := telemetry.Event{Event: telemetry.EvToolCheck, Method: inst.Method, Status: telemetry.StFailed, ErrorType: telemetry.Kind(err)}
				e.Tool, e.Version = a.publicTool(name, inst.Version)
				a.usage.Add(e)
			}
			fail(name, fmt.Sprintf("`%s %s` failed: %v", name, strings.Join(t.VersionArgs, " "), err))
			continue
		}
		ok(name, line)
	}

	fmt.Println()
	if failures > 0 {
		fmt.Printf("%s %d problem(s) found\n", ui.Fail(), failures)
	} else {
		fmt.Printf("%s Everything looks good\n", ui.OK())
	}
	return failures
}

// probe runs a tool's version command and returns the line of output that
// reports the version. wantExit is the exit status the command ends with
// when all is well, for the few tools where that is not 0.
func probe(ctx context.Context, bin string, args []string, version string, wantExit int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	if ctx.Err() != nil {
		return "", fmt.Errorf("timed out")
	}
	// Some tools print a banner first, so the line naming the installed
	// version wins over the first line.
	var first string
	for _, l := range strings.Split(string(out), "\n") {
		l = strings.TrimSpace(stripANSI(l))
		if l == "" {
			continue
		}
		if first == "" {
			first = l
		}
		if strings.Contains(l, version) {
			first = l
			break
		}
	}
	var xe *exec.ExitError
	if wantExit != 0 && errors.As(err, &xe) && xe.ExitCode() == wantExit {
		err = nil
	}
	if err != nil {
		if first != "" {
			return "", fmt.Errorf("%v (%s)", err, first)
		}
		return "", err
	}
	return ui.Truncate(first, 70), nil
}

func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			i += 2
			for i < len(s) && (s[i] < '@' || s[i] > '~') {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func onPath(dir string) bool {
	dir = filepath.Clean(dir)
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if p != "" && strings.EqualFold(filepath.Clean(p), dir) {
			return true
		}
	}
	return false
}

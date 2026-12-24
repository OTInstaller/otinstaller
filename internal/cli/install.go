package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/backend"
	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/shim"
	"github.com/otinstaller/otinstaller/internal/state"
	"github.com/otinstaller/otinstaller/internal/telemetry"
	"github.com/otinstaller/otinstaller/internal/ui"
)

type installOpts struct {
	method  string
	version string
	latest  bool
	force   bool
}

// install installs one tool and records it. It returns the existing
// install untouched when that already satisfies the request.
func (a *app) install(ctx context.Context, name string, o installOpts) (_ *state.Installed, err error) {
	t, err := a.tool(name)
	if err != nil {
		return nil, err
	}
	// What is reported of an install; see `ot telemetry`.
	started := time.Now()
	ev := telemetry.Event{Event: telemetry.EvToolInstall, Action: "install", Pin: "pin"}
	defer func() {
		// An install that was not started, or that stopped at something
		// another install of this run failed on, has nothing of its own to
		// report: the cause is in that install's event.
		var nt *notTried
		if ev.Event == "" || errors.As(err, &nt) {
			return
		}
		a.reportTool(ev, t, err, started)
		if err != nil {
			err = &reported{err}
		}
	}()

	m, err := t.MethodFor(a.env.OS, a.env.Arch, o.method)
	if err != nil {
		return nil, err
	}
	ev.Method = m.Method
	b, err := backend.For(m.Method, a.env)
	if err != nil {
		return nil, err
	}
	if err := a.blocked(t, m); err != nil {
		return nil, err
	}

	version := m.Version
	switch {
	case m.Method == registry.System:
		version = backend.SystemVersion
	case o.version != "":
		version = o.version
		if version != m.Version {
			ev.Pin = "chosen"
		}
	case o.latest:
		ev.Pin = "latest"
		v, err := b.Latest(ctx, m)
		if err != nil {
			return nil, fmt.Errorf("finding the latest %s release: %w", t.Name, err)
		}
		if v != "" {
			version = v
		}
	}
	ev.Version = version

	old := a.st.Get(t.Name)
	damaged := old != nil && !filesIntact(old)
	if damaged {
		info("%s files of %s are missing or empty; installing it again", ui.Warn(), ui.Bold(t.Name))
	}
	if old != nil && !o.force && !damaged && old.Method == m.Method && old.Version == version {
		info("%s %s %s is already installed", ui.OK(), ui.Bold(t.Name), version)
		ev.Event = "" // nothing was installed, so there is nothing to report
		return old, nil
	}
	switch {
	case old != nil && old.Method == m.Method && old.Version == version:
		ev.Action = "reinstall"
	case old != nil:
		ev.Action = "update"
	}

	how := version + " via " + m.Method
	if m.Method == registry.System {
		how = "with the system package manager"
	}
	info("%s Installing %s %s", ui.Cyan("→"), ui.Bold(t.Name), ui.Dim(how))
	if t.Status == "unmaintained" {
		info("  %s %s is no longer maintained upstream and may not work with current sites", ui.Warn(), t.Name)
	}
	inst, err := b.Install(ctx, t, m, version)
	if err != nil {
		// A uv that could not connect at all will not for the next tool.
		var ce *backend.CommandError
		if errors.As(err, &ce) && ce.Unreachable && a.uvOffline == nil {
			a.uvOffline = ce
		}
		var nt *notTried
		if errors.As(err, &nt) {
			return nil, err
		}
		return nil, fmt.Errorf("installing %s: %w", t.Name, err)
	}
	inst.InstalledAt = time.Now().UTC()

	// Clear out what the new install replaced.
	if old != nil && (old.Method != inst.Method || (old.Dir != "" && old.Dir != inst.Dir)) {
		if ob, err := backend.For(old.Method, a.env); err == nil {
			if err := ob.Remove(ctx, old); err != nil {
				info("  %s could not remove the previous %s install: %v", ui.Warn(), old.Method, err)
			}
		}
	}

	// System tools are already on PATH under their own name; a shim would
	// only shadow them.
	if old != nil && old.Shim != "" {
		os.Remove(old.Shim)
	}
	if inst.Method != registry.System {
		if exe, err := os.Executable(); err == nil {
			if p, err := shim.Write(paths.Bin(), exe, t.Name, a.env.OS); err == nil {
				inst.Shim = p
			} else {
				info("  %s could not write a launcher in %s: %v", ui.Warn(), paths.Bin(), err)
			}
		}
	}

	if err := a.st.Put(inst); err != nil {
		return nil, err
	}
	if inst.Method == registry.System {
		info("%s %s is ready", ui.OK(), ui.Bold(t.Name))
	} else {
		info("%s %s %s installed", ui.OK(), ui.Bold(t.Name), inst.Version)
	}
	return inst, nil
}

// filesIntact reports whether the files an install is started from are still
// there and hold something. An install cut short by a full disk, or cleaned
// up by antivirus software, leaves them out or empty.
func filesIntact(inst *state.Installed) bool {
	if inst.Method == registry.System || inst.Method == registry.Docker {
		return true
	}
	for _, p := range []string{inst.Bin, inst.Entry} {
		if p == "" {
			continue
		}
		if fi, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) || err == nil && fi.Size() == 0 {
			return false
		}
	}
	return true
}

func (a *app) installCmd() *cobra.Command {
	var o installOpts
	var all bool
	var category, from string
	cmd := &cobra.Command{
		Use:   "install [tool[@version]]...",
		Short: "Install one or more tools",
		Long: `Install one or more tools.

ot installs the version pinned in its registry and verifies release
downloads against the checksums published with the release. Write
tool@version to have another version of one tool.

With no tool names, ot opens a list to pick from. --category installs every
tool of one kind, and --from the tools named in a file, one per line, as
"ot list --lock" writes them: that is how to set a second machine up like
the first.`,
		Example: `  ot install sherlock
  ot install subfinder httpx gitleaks
  ot install trufflehog --method docker
  ot install maigret --latest
  ot install sherlock@0.16.0
  ot install --category username
  ot list --lock > tools.txt && ot install --from tools.txt`,
		ValidArgsFunction: a.completeTools(false),
		RunE: func(cmd *cobra.Command, args []string) error {
			if all {
				if len(args) > 0 || category != "" || from != "" {
					return usageErr(errors.New("use --all or name tools, not both"))
				}
				args = a.installableHere()
			}
			if from != "" {
				lines, err := readList(from, cmd.InOrStdin(), "tools")
				if err != nil {
					return usageErr(err)
				}
				args = append(args, lines...)
			}
			if category != "" {
				names, err := a.inCategory(category)
				if err != nil {
					return err
				}
				args = append(args, names...)
			}
			if len(args) == 0 {
				picked, err := a.pickTools()
				if err != nil {
					return err
				}
				args = picked
			}
			wanted, err := installList(args)
			if err != nil {
				return usageErr(err)
			}
			args = args[:0]
			for _, w := range wanted {
				args = append(args, w.name)
			}
			if o.version != "" && len(args) > 1 {
				return usageErr(errors.New("--version applies to one tool; write tool@version to give each its own"))
			}
			if o.version != "" && o.latest {
				return usageErr(errors.New("use --version or --latest, not both"))
			}
			for _, w := range wanted {
				if w.version != "" && (o.version != "" || o.latest) {
					return usagef("%s@%s names a version, and so does --version or --latest: use one", w.name, w.version)
				}
			}
			run := installRun{total: len(wanted)}
			for _, w := range wanted {
				name, opts := w.name, o
				if w.version != "" {
					opts.version = w.version
				}
				if _, err := a.install(cmd.Context(), name, opts); err != nil {
					if cmd.Context().Err() != nil {
						return &kindError{"cancelled", errors.New("interrupted")}
					}
					run.fail(name, err)
				}
			}
			// Each failure is printed where it happened, with its reason.
			if run.any() {
				run.summary()
				return run.err()
			}
			info("\nRun a tool with %s", ui.Bold("ot run "+args[0]+" --help"))
			return nil
		},
	}
	cmd.Flags().StringVarP(&o.method, "method", "m", "", "install method: github, uv, source, docker or system (default: best for this platform)")
	cmd.Flags().StringVar(&o.version, "version", "", "install this version instead of the pinned one")
	cmd.Flags().BoolVar(&o.latest, "latest", false, "install the newest upstream release instead of the pinned one")
	cmd.Flags().BoolVarP(&o.force, "force", "f", false, "reinstall even if already installed")
	cmd.Flags().BoolVar(&all, "all", false, "install every tool available for this platform")
	cmd.Flags().StringVarP(&category, "category", "c", "", "install every tool in this category that is available for this platform")
	cmd.Flags().StringVar(&from, "from", "", "install the tools named in this file, one per line (\"-\" reads standard input)")
	cmd.RegisterFlagCompletionFunc("category", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		if err := a.load(); err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return a.categories(), cobra.ShellCompDirectiveNoFileComp
	})
	cmd.RegisterFlagCompletionFunc("method", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return []string{registry.GitHub, registry.UV, registry.Source, registry.Docker, registry.System}, cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

func (a *app) updateCmd() *cobra.Command {
	var latest, check bool
	cmd := &cobra.Command{
		Use:     "update [tool]...",
		Aliases: []string{"upgrade"},
		Short:   "Update installed tools",
		Long: `Update installed tools to the versions pinned in ot's registry.

With --latest, ot asks GitHub and PyPI for each tool's newest release
instead. With no tool names, every installed tool is considered.`,
		ValidArgsFunction: a.completeTools(true),
		RunE: func(cmd *cobra.Command, args []string) error {
			names := args
			if len(names) == 0 {
				names = a.st.Names()
			}
			if len(names) == 0 {
				info("Nothing is installed yet.")
				return nil
			}
			var failed []string
			var run installRun
			// cause is the first failure that is more than a tool that is not
			// installed, and so has something to say about ot.
			var cause error
			pending := 0
			for _, name := range names {
				inst := a.st.Get(strings.ToLower(name))
				if inst == nil {
					info("%s %s is not installed", ui.Fail(), name)
					failed = append(failed, name)
					continue
				}
				target, skip, err := a.updateTarget(cmd.Context(), inst, latest)
				switch {
				case err != nil:
					info("%s %s: %v", ui.Fail(), inst.Name, err)
					failed = append(failed, inst.Name)
					if cause == nil {
						cause = err
					}
				case skip != "":
					info("%s %s %s", ui.Dim("-"), ui.Bold(inst.Name), ui.Dim(skip))
				case !versionLess(inst.Version, target):
					info("%s %s %s is up to date", ui.OK(), ui.Bold(inst.Name), inst.Version)
				case check:
					pending++
					info("%s %s %s → %s", ui.Yellow("↑"), ui.Bold(inst.Name), inst.Version, ui.Green(target))
				default:
					if _, err := a.install(cmd.Context(), inst.Name, installOpts{method: inst.Method, version: target}); err != nil {
						if cmd.Context().Err() != nil {
							return &kindError{"cancelled", errors.New("interrupted")}
						}
						run.fail(inst.Name, err)
					}
				}
			}
			if check && pending > 0 {
				info("\n%d update(s) available. Run the same command without --check to install.", pending)
			}
			if len(run.skipped) > 0 {
				info("%s Not tried, for a reason given above: %s", ui.Dim("-"), strings.Join(run.skipped, ", "))
			}
			if len(failed) > 0 {
				// A tool that is not installed, or whose newest version could
				// not be looked up, has no event of its own to say why.
				msg := "could not update: " + strings.Join(append(failed, run.failed...), ", ")
				if cause == nil {
					return &kindError{"not_installed", errors.New(msg)}
				}
				return &kindError{telemetry.Kind(cause), &because{msg, cause}}
			}
			// A failed update has been printed and has its own event.
			return run.err()
		},
	}
	cmd.Flags().BoolVar(&latest, "latest", false, "use each tool's newest upstream release instead of the registry pin")
	cmd.Flags().BoolVar(&check, "check", false, "show what would be updated without installing")
	return cmd
}

// updateTarget works out the version an installed tool should move to. A
// non-empty skip explains why the tool is left alone.
func (a *app) updateTarget(ctx context.Context, inst *state.Installed, latest bool) (target, skip string, err error) {
	if inst.Method == registry.System {
		return "", "is managed by your system package manager", nil
	}
	t, ok := a.reg.Get(inst.Name)
	if !ok {
		return "", "is no longer in the registry", nil
	}
	m, err := t.MethodFor(a.env.OS, a.env.Arch, inst.Method)
	if err != nil {
		return "", "", err
	}
	if !latest {
		return m.Version, "", nil
	}
	b, err := backend.For(m.Method, a.env)
	if err != nil {
		return "", "", err
	}
	v, err := b.Latest(ctx, m)
	if err != nil {
		return "", "", err
	}
	if v == "" {
		return m.Version, "", nil
	}
	return v, "", nil
}

// versionLess reports whether version a is older than b.
func versionLess(a, b string) bool { return registry.VersionLess(a, b) }

func (a *app) removeCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "remove <tool>...",
		Aliases:           []string{"rm", "uninstall"},
		Short:             "Remove installed tools",
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: a.completeTools(true),
		RunE: func(cmd *cobra.Command, args []string) error {
			var failed []string
			for _, name := range args {
				if err := a.remove(cmd.Context(), strings.ToLower(name)); err != nil {
					info("%s %v", ui.Fail(), err)
					failed = append(failed, name)
				}
			}
			if len(failed) > 0 {
				return &exitError{code: 1}
			}
			return nil
		},
	}
}

func (a *app) remove(ctx context.Context, name string) error {
	inst := a.st.Get(name)
	if inst == nil {
		return fmt.Errorf("%s is not installed", name)
	}
	if name == "uv" {
		var users []string
		for _, n := range a.st.Names() {
			if u := a.st.Get(n); u != nil && (u.Method == registry.UV || u.Method == registry.Source) {
				users = append(users, n)
			}
		}
		if len(users) > 0 {
			return fmt.Errorf("uv is still needed by: %s. Remove those first", strings.Join(users, ", "))
		}
	}
	b, err := backend.For(inst.Method, a.env)
	if err != nil {
		return err
	}
	if err := b.Remove(ctx, inst); err != nil {
		return fmt.Errorf("removing %s: %w", name, err)
	}
	if a.usage != nil {
		e := telemetry.Event{Event: telemetry.EvToolRemove, Method: inst.Method, Status: telemetry.StOK}
		e.Tool, e.Version = a.publicTool(name, inst.Version)
		a.usage.Add(e)
	}
	if inst.Shim != "" {
		os.Remove(inst.Shim)
	}
	if err := a.st.Delete(name); err != nil {
		return err
	}
	if inst.Method == registry.System {
		info("%s %s is no longer managed by ot. The system package is still installed; remove it with your package manager if you want it gone.", ui.OK(), ui.Bold(name))
		return nil
	}
	info("%s %s removed", ui.OK(), ui.Bold(name))
	return nil
}

// pickTools lets the user choose tools to install from an interactive list.
func (a *app) pickTools() ([]string, error) {
	if !a.env.Interactive {
		return nil, usageErr(errors.New("name the tools to install, such as `ot install sherlock`; `ot list` shows them all"))
	}
	tools := a.reg.All()
	items := make([]ui.PickItem, len(tools))
	for i, t := range tools {
		items[i] = ui.PickItem{Label: t.Name, Detail: t.Description}
		if a.st.Get(t.Name) != nil {
			items[i].Tag = "installed"
		}
	}
	chosen, err := ui.Pick("Choose tools to install", items)
	if errors.Is(err, ui.ErrCancelled) {
		return nil, &kindError{"cancelled", err}
	}
	if err != nil {
		return nil, err
	}
	names := make([]string, len(chosen))
	for i, c := range chosen {
		names[i] = tools[c].Name
	}
	return names, nil
}

// wantedTool is one tool to install, with the version asked for, if any.
type wantedTool struct{ name, version string }

// installList reads the tools named on the command line or in a file: each
// is a name, or name@version. A name given twice is installed once, and
// must not ask for two versions.
func installList(args []string) ([]wantedTool, error) {
	var out []wantedTool
	at := map[string]int{}
	for _, arg := range args {
		// A list file may say what a tool is for after its name.
		if i := strings.Index(arg, "#"); i >= 0 {
			arg = arg[:i]
		}
		name, version, pinned := strings.Cut(strings.TrimSpace(arg), "@")
		name, version = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(version)
		switch {
		case name == "" && !pinned:
			continue
		case name == "" || pinned && version == "":
			return nil, fmt.Errorf("%q is not a tool or tool@version", strings.TrimSpace(arg))
		}
		if i, seen := at[name]; seen {
			switch {
			case out[i].version == version || version == "":
			case out[i].version == "":
				out[i].version = version
			default:
				return nil, fmt.Errorf("%s is asked for at both %s and %s", name, out[i].version, version)
			}
			continue
		}
		at[name] = len(out)
		out = append(out, wantedTool{name, version})
	}
	return out, nil
}

// categories lists every category a tool is in.
func (a *app) categories() []string {
	var out []string
	for _, t := range a.reg.All() {
		for _, c := range t.Categories {
			if !hasFold(out, c) {
				out = append(out, c)
			}
		}
	}
	sort.Strings(out)
	return out
}

// inCategory names the tools of a category that can be installed here.
func (a *app) inCategory(category string) ([]string, error) {
	category = strings.TrimSpace(category)
	var names []string
	known := false
	for _, t := range a.reg.All() {
		if !hasFold(t.Categories, category) {
			continue
		}
		known = true
		if _, err := t.MethodFor(a.env.OS, a.env.Arch, ""); err == nil {
			names = append(names, t.Name)
		}
	}
	switch {
	case !known:
		return nil, usagef("no tool is in the category %q. The categories are: %s", category, strings.Join(a.categories(), ", "))
	case len(names) == 0:
		return nil, &kindError{"unsupported", fmt.Errorf("none of the tools in the category %q can be installed on %s/%s", category, a.env.OS, a.env.Arch)}
	}
	return names, nil
}

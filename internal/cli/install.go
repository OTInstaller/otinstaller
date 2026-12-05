package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/backend"
	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/shim"
	"github.com/otinstaller/otinstaller/internal/state"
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
func (a *app) install(ctx context.Context, name string, o installOpts) (*state.Installed, error) {
	t, err := a.tool(name)
	if err != nil {
		return nil, err
	}
	m, err := t.MethodFor(a.env.OS, a.env.Arch, o.method)
	if err != nil {
		return nil, err
	}
	b, err := backend.For(m.Method, a.env)
	if err != nil {
		return nil, err
	}

	version := m.Version
	switch {
	case m.Method == registry.System:
		version = backend.SystemVersion
	case o.version != "":
		version = o.version
	case o.latest:
		v, err := b.Latest(ctx, m)
		if err != nil {
			return nil, fmt.Errorf("finding the latest %s release: %w", t.Name, err)
		}
		if v != "" {
			version = v
		}
	}

	old := a.st.Get(t.Name)
	if old != nil && !o.force && old.Method == m.Method && old.Version == version {
		info("%s %s %s is already installed", ui.OK(), ui.Bold(t.Name), version)
		return old, nil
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

func (a *app) installCmd() *cobra.Command {
	var o installOpts
	var all bool
	cmd := &cobra.Command{
		Use:   "install [tool]...",
		Short: "Install one or more tools",
		Long: `Install one or more tools.

ot installs the version pinned in its registry and verifies release
downloads against the checksums published with the release.

With no tool names, ot opens a list to pick from.`,
		Example: `  ot install sherlock
  ot install subfinder httpx gitleaks
  ot install trufflehog --method docker
  ot install maigret --latest`,
		ValidArgsFunction: a.completeTools(false),
		RunE: func(cmd *cobra.Command, args []string) error {
			if all {
				if len(args) > 0 {
					return errors.New("use --all or name tools, not both")
				}
				args = a.installableHere()
			}
			if len(args) == 0 {
				picked, err := a.pickTools()
				if err != nil {
					return err
				}
				args = picked
			}
			if o.version != "" && len(args) > 1 {
				return errors.New("--version applies to one tool; install the others separately")
			}
			if o.version != "" && o.latest {
				return errors.New("use --version or --latest, not both")
			}
			var failed []string
			for _, name := range args {
				if _, err := a.install(cmd.Context(), name, o); err != nil {
					if cmd.Context().Err() != nil {
						return errors.New("interrupted")
					}
					info("%s %v", ui.Fail(), err)
					failed = append(failed, name)
				}
			}
			if len(failed) > 0 {
				if len(args) == 1 {
					return &exitError{1} // the reason is already printed
				}
				return fmt.Errorf("%d of %d tools failed to install: %s", len(failed), len(args), strings.Join(failed, ", "))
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
				case skip != "":
					info("%s %s %s", ui.Dim("-"), ui.Bold(inst.Name), ui.Dim(skip))
				case !versionLess(inst.Version, target):
					info("%s %s %s is up to date", ui.OK(), ui.Bold(inst.Name), inst.Version)
				case check:
					pending++
					info("%s %s %s → %s", ui.Yellow("↑"), ui.Bold(inst.Name), inst.Version, ui.Green(target))
				default:
					if _, err := a.install(cmd.Context(), inst.Name, installOpts{method: inst.Method, version: target}); err != nil {
						info("%s %v", ui.Fail(), err)
						failed = append(failed, inst.Name)
					}
				}
			}
			if check && pending > 0 {
				info("\n%d update(s) available. Run the same command without --check to install.", pending)
			}
			if len(failed) > 0 {
				return fmt.Errorf("could not update: %s", strings.Join(failed, ", "))
			}
			return nil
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
				return &exitError{1}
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
		return nil, errors.New("name the tools to install, such as `ot install sherlock`; `ot list` shows them all")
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
	if err != nil {
		return nil, err
	}
	names := make([]string, len(chosen))
	for i, c := range chosen {
		names[i] = tools[c].Name
	}
	return names, nil
}

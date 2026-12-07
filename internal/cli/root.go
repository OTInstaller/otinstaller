// Package cli defines the ot command line.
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
	"github.com/otinstaller/otinstaller/internal/proxy"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/secrets"
	"github.com/otinstaller/otinstaller/internal/selfupdate"
	"github.com/otinstaller/otinstaller/internal/state"
	"github.com/otinstaller/otinstaller/internal/telemetry"
	"github.com/otinstaller/otinstaller/internal/ui"
)

// app is the state shared by every command.
type app struct {
	// version is this copy of ot's own version, or "dev".
	version string
	noColor bool
	yes     bool

	reg  *registry.Registry
	st   *state.State
	env  *backend.Env
	keys *secrets.Store
	// proxy is what tools are sent through, if the run asked for one.
	proxy *proxy.Setting

	// usage collects what this run reports about itself, and is nil when it
	// reports nothing; see usage.go. sending is closed when a send started
	// alongside the command is over, and scans counts how tools did.
	usage   *telemetry.Recorder
	sending chan struct{}
	scans   map[[2]string]*telemetry.Event
	// command is the command that is running, as ot names it, and ran the
	// tool `ot run` was asked for.
	command string
	ran     string

	// uvFailed is why uv could not be had in this run, once that is known:
	// it is not tried again for every Python tool. uvOffline is the failure
	// of a uv that could not connect to anything. See failures.go.
	uvFailed  *notTried
	uvOffline *backend.CommandError
}

// exitError carries a wrapped tool's exit code out through cobra without
// printing an error message of ot's own. cause is set when ot has printed
// why the command failed and nothing else in the run's report says so.
type exitError struct {
	code  int
	cause error
}

func (e *exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// Execute runs ot and returns the process exit code.
func Execute(ctx context.Context, version string) int {
	a := &app{version: version}
	started := time.Now()
	// A panic is a fault in ot. It is reported, without what it was given,
	// and then left to end the program as it would have.
	defer func() {
		if v := recover(); v != nil {
			a.reportCrash(v, a.command)
			panic(v)
		}
	}()
	// What to do once the command has finished: mention a newer release of ot.
	var afterwards func()
	root := &cobra.Command{
		Use:   "ot",
		Short: "One CLI for open-source OSINT tools",
		Long: `ot installs, updates and runs open-source OSINT tools.

Each tool is installed in isolation under ~/.ot, from a pinned and
checksum-verified release, so nothing touches your system Python or PATH.`,
		Example: `  ot list                      see every tool
  ot search username           find tools for a kind of target
  ot install sherlock          install one
  ot run sherlock johndoe      run it; arguments pass straight through
  ot scan username johndoe     run every username tool and merge the results`,
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.load(); err != nil {
				return err
			}
			a.command, _ = commandName(cmd)
			a.startUsage(cmd)
			if a.updateCheckWanted(cmd) {
				done := []func(){
					a.startUpdateCheck(selfupdate.New().Latest),
					a.startRegistryRefresh(newIndexFetcher().fetch, updateCheckWait),
				}
				afterwards = func() {
					for _, f := range done {
						f()
					}
				}
			}
			return nil
		},
	}
	root.PersistentFlags().BoolVar(&a.noColor, "no-color", false, "disable coloured output")
	root.PersistentFlags().BoolVarP(&a.yes, "yes", "y", false, "answer yes to confirmation prompts")
	root.AddCommand(
		a.listCmd(), a.searchCmd(), a.infoCmd(),
		a.installCmd(), a.updateCmd(), a.removeCmd(),
		a.runCmd(), a.scanCmd(), a.caseCmd(), a.keysCmd(), a.doctorCmd(), a.registryCmd(), a.mcpCmd(version), a.telemetryCmd(version), a.selfUpdateCmd(),
	)
	// On Windows an update leaves the previous executable behind; it can go now.
	if exe, err := os.Executable(); err == nil {
		selfupdate.Cleanup(exe)
	}

	ran, err := root.ExecuteContextC(ctx)
	a.finishUsage(ran, err, started)
	if err == nil {
		if afterwards != nil {
			afterwards()
		}
		return 0
	}
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	fmt.Fprintln(os.Stderr, ui.Red("error:"), err)
	return 1
}

// load reads the registry and install state. It is safe to call twice;
// shell completion calls it without going through PersistentPreRunE.
func (a *app) load() error {
	if a.reg != nil {
		return nil
	}
	ui.Init(a.noColor)
	reg, err := registry.Load(paths.Registry(), a.publishedIndex())
	if err != nil {
		return err
	}
	st, err := state.Load(paths.State())
	if err != nil {
		return err
	}
	env := backend.NewEnv()
	env.Yes = a.yes
	env.Interactive = ui.Interactive()
	env.Confirm = ui.Confirm
	env.Progress = ui.Progress()
	env.Spin = ui.Spin
	env.ShimDir = paths.Bin()
	env.EnsureUV = a.ensureUV
	a.reg, a.st, a.env = reg, st, env
	return nil
}

// tool looks a tool up, suggesting near matches for a typo.
func (a *app) tool(name string) (*registry.Tool, error) {
	if t, ok := a.reg.Get(name); ok {
		return t, nil
	}
	msg := fmt.Sprintf("unknown tool %q", name)
	if s := a.reg.Suggest(name); len(s) > 0 {
		msg += "; did you mean " + strings.Join(s, ", ") + "?"
	}
	return nil, &kindError{"validation", errors.New(msg + "\nRun `ot list` to see every tool.")}
}

// ensureUV finds a uv executable, installing ot's own copy if there is none.
func (a *app) ensureUV(ctx context.Context) (string, error) {
	if inst := a.st.Get("uv"); inst != nil {
		if _, err := os.Stat(inst.Bin); err == nil {
			return inst.Bin, nil
		}
	}
	if p, err := a.env.LookPath("uv"); err == nil {
		return p, nil
	}
	// One try a run: a uv that could not be installed for the first Python
	// tool cannot be installed for the next one either.
	if a.uvFailed != nil {
		return "", a.uvFailed
	}
	inst, err := a.install(ctx, "uv", installOpts{})
	if err != nil {
		if !errors.As(err, &a.uvFailed) {
			a.uvFailed = &notTried{"uv, which Python tools need, could not be installed", err}
		}
		return "", a.uvFailed
	}
	return inst.Bin, nil
}

// completeTools completes tool names: every registry tool, or only the
// installed ones.
func (a *app) completeTools(installedOnly bool) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		if err := a.load(); err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		var names []string
		if installedOnly {
			names = a.st.Names()
		} else {
			for _, t := range a.reg.All() {
				names = append(names, t.Name+"\t"+t.Description)
			}
		}
		return names, cobra.ShellCompDirectiveNoFileComp
	}
}

func info(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/backend"
	"github.com/otinstaller/otinstaller/internal/oserr"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/ui"
)

func (a *app) runCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run <tool> [args]...",
		Short: "Run an installed tool",
		Long: `Run an installed tool. Everything after the tool name is passed to the
tool unchanged, and ot exits with the tool's exit code.

ot's own options go before the tool's name.

` + proxyHelp,
		Example: `  ot run sherlock johndoe --timeout 5
  ot run subfinder -d example.com -silent
  ot run exiftool photo.jpg
  ot run --tor sherlock johndoe`,
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: a.completeTools(true),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, rest := strings.ToLower(args[0]), args[1:]
			if len(rest) > 0 && rest[0] == "--" {
				rest = rest[1:]
			}
			if err := a.useProxy(cmd); err != nil {
				return err
			}
			return a.run(cmd, name, rest)
		},
	}
	// Stop parsing ot's flags at the tool name, so `ot run nmap -sV host`
	// hands -sV to nmap.
	cmd.Flags().SetInterspersed(false)
	proxyFlags(cmd)
	return cmd
}

func (a *app) run(cmd *cobra.Command, name string, args []string) error {
	t, err := a.tool(name)
	if err != nil {
		return err
	}
	a.ran = t.Name
	// Decided before anything is installed or started: a tool that would
	// connect directly is not run when a proxy was asked for.
	if a.proxy != nil {
		if why := a.proxy.Why(t.Name); why != "" {
			return a.proxyRefusal(t.Name, why)
		}
	}
	inst := a.st.Get(t.Name)
	if inst == nil {
		if !a.yes {
			if !a.env.Interactive {
				return &kindError{"not_installed", fmt.Errorf("%s is not installed. Run `ot install %s` first", t.Name, t.Name)}
			}
			ok, err := ui.Confirm(fmt.Sprintf("%s is not installed. Install it now?", t.Name))
			if err != nil {
				return err
			}
			if !ok {
				return &kindError{"cancelled", errors.New("cancelled")}
			}
		}
		if inst, err = a.install(cmd.Context(), t.Name, installOpts{}); err != nil {
			return err
		}
	}

	if t.ActiveScan && !a.st.Acked(t.Name) {
		info("%s %s sends traffic to its target. Only scan systems you own or have written permission to test.", ui.Warn(), ui.Bold(t.Name))
		info("  %s", ui.Dim("This notice is shown once per tool."))
		if err := a.st.Ack(t.Name); err != nil {
			return err
		}
	}

	environ := os.Environ()
	if a.proxy != nil {
		// Asked again now that the tool is installed, for how it is installed.
		if why := a.proxyBlock(t.Name); why != "" {
			return a.proxyRefusal(t.Name, why)
		}
		args = a.proxy.Args(t.Name, args)
		environ = a.proxy.Environ(t.Name, environ)
		a.proxyNotice(t.Name)
	}

	b, err := backend.For(inst.Method, a.env)
	if err != nil {
		return err
	}
	c, err := b.Command(inst, args)
	if err != nil {
		return err
	}
	keys, err := a.toolEnv(t)
	if err != nil {
		return err
	}
	c.Env = append(environ, keys...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	// The child is not tied to ot's context: Ctrl+C reaches it directly
	// from the terminal, and it gets to shut down and print partial results.
	err = c.Run()
	var xe *exec.ExitError
	if errors.As(err, &xe) {
		return &exitError{code: xe.ExitCode()}
	}
	if err != nil {
		err = fmt.Errorf("starting %s: %w", t.Name, err)
		if advice := backend.FileAdvice(err); advice != "" {
			return fmt.Errorf("%w\n%s", err, advice)
		}
		if inst.Method != registry.System && (oserr.Reason(err) == oserr.BadProgram || errors.Is(err, fs.ErrNotExist)) {
			return &kindError{oserr.BadProgram, fmt.Errorf("%w\nIts files are damaged or incomplete. Run `ot install %s --force` to install it again", err, t.Name)}
		}
		return err
	}
	return nil
}

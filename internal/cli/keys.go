package cli

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/secrets"
	"github.com/otinstaller/otinstaller/internal/ui"
)

// keyStore opens the key file once per run.
func (a *app) keyStore() (*secrets.Store, error) {
	if a.keys == nil {
		s, err := secrets.Open(paths.Keys())
		if err != nil {
			return nil, err
		}
		a.keys = s
	}
	return a.keys, nil
}

// toolEnv returns the stored keys a tool declares, as NAME=value pairs. A
// tool only ever receives the keys its own manifest lists, and a variable
// already set in the shell wins over the stored one.
func (a *app) toolEnv(t *registry.Tool) ([]string, error) {
	if len(t.Env) == 0 {
		return nil, nil
	}
	store, err := a.keyStore()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range t.Env {
		if _, set := os.LookupEnv(e.Name); set {
			continue
		}
		v, ok, err := store.Get(e.Name)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, e.Name+"="+v)
		}
	}
	return out, nil
}

// keyUsers maps each key name declared in the registry to its description
// and the tools that read it.
func (a *app) keyUsers() (desc map[string]string, users map[string][]string) {
	desc, users = map[string]string{}, map[string][]string{}
	for _, t := range a.reg.All() {
		for _, e := range t.Env {
			users[e.Name] = append(users[e.Name], t.Name)
			if desc[e.Name] == "" {
				desc[e.Name] = e.Description
			}
		}
	}
	return desc, users
}

func (a *app) keysCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "keys",
		Short: "Store the API keys tools need",
		Long: `Store the API keys tools need.

Some tools unlock extra sources when given an API key in an environment
variable. Store the key once here and ot passes it to the tools that
declare it, and to no others. A variable already set in your shell takes
precedence.

Keys live in ~/.ot/keys.json: encrypted for your Windows account on
Windows, and in a file only you can read on macOS and Linux.`,
	}

	list := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "Show which keys tools can use and which are stored",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			store, err := a.keyStore()
			if err != nil {
				return err
			}
			desc, users := a.keyUsers()
			names := map[string]bool{}
			for n := range users {
				names[n] = true
			}
			for _, n := range store.Names() {
				names[n] = true
			}
			sorted := make([]string, 0, len(names))
			for n := range names {
				sorted = append(sorted, n)
			}
			sort.Strings(sorted)
			var rows [][]string
			for _, n := range sorted {
				status := ui.Dim("-")
				switch {
				case os.Getenv(n) != "":
					status = ui.Green("✓ from shell")
				case store.Has(n):
					status = ui.Green("✓ stored")
				}
				used := strings.Join(users[n], ", ")
				if used == "" {
					used = ui.Dim("no tool")
				}
				rows = append(rows, []string{ui.Bold(n), status, used, desc[n]})
			}
			ui.Table(os.Stdout, []string{"KEY", "SET", "USED BY", "PURPOSE"}, rows)
			return nil
		},
	}

	set := &cobra.Command{
		Use:   "set <NAME>",
		Short: "Store a key (the value is read from a hidden prompt or stdin)",
		Long: `Store a key. The value is never taken from the command line, where it
would land in your shell history. ot asks for it with a hidden prompt, or
reads one line from stdin when input is piped.`,
		Example: `  ot keys set NUMVERIFY_API_KEY
  cat key.txt | ot keys set NUMVERIFY_API_KEY`,
		Args: cobra.ExactArgs(1),
		ValidArgsFunction: func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
			if a.load() != nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			_, users := a.keyUsers()
			var names []string
			for n := range users {
				names = append(names, n)
			}
			sort.Strings(names)
			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(_ *cobra.Command, args []string) error {
			name := strings.ToUpper(args[0])
			if !secrets.ValidName(name) {
				return fmt.Errorf("%q is not a valid key name: use capitals, digits and underscores", args[0])
			}
			store, err := a.keyStore()
			if err != nil {
				return err
			}
			var value string
			if ui.Interactive() {
				value, err = ui.ReadSecret("Value for " + name + ": ")
			} else {
				var line string
				line, err = bufio.NewReader(os.Stdin).ReadString('\n')
				value = line
				if line != "" {
					err = nil
				}
			}
			if err != nil {
				return fmt.Errorf("reading the value: %w", err)
			}
			value = strings.TrimSpace(value)
			if value == "" {
				return errors.New("no value given; nothing was stored")
			}
			if err := store.Set(name, value); err != nil {
				return err
			}
			_, users := a.keyUsers()
			if len(users[name]) == 0 {
				info("%s %s stored, but no tool in the registry declares it, so nothing will receive it yet", ui.Warn(), ui.Bold(name))
				return nil
			}
			info("%s %s stored; passed to %s", ui.OK(), ui.Bold(name), strings.Join(users[name], ", "))
			return nil
		},
	}

	remove := &cobra.Command{
		Use:     "remove <NAME>...",
		Aliases: []string{"rm", "unset"},
		Short:   "Delete stored keys",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			store, err := a.keyStore()
			if err != nil {
				return err
			}
			missing := 0
			for _, arg := range args {
				name := strings.ToUpper(arg)
				ok, err := store.Delete(name)
				if err != nil {
					return err
				}
				if !ok {
					missing++
					info("%s %s is not stored", ui.Fail(), name)
					continue
				}
				info("%s %s removed", ui.OK(), ui.Bold(name))
			}
			if missing > 0 {
				return &exitError{code: 1}
			}
			return nil
		},
	}

	cmd.AddCommand(list, set, remove)
	return cmd
}

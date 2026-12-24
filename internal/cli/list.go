package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/ui"
)

// toolView is the JSON shape of a tool in list, search and info output.
type toolView struct {
	*registry.Tool
	Installed        bool   `json:"installed"`
	InstalledVersion string `json:"installed_version,omitempty"`
	InstalledMethod  string `json:"installed_method,omitempty"`
	// Method and Version are what `ot install` would use on this machine.
	Method  string `json:"default_method,omitempty"`
	Version string `json:"default_version,omitempty"`
}

func (a *app) view(t *registry.Tool) toolView {
	v := toolView{Tool: t}
	if m, err := t.MethodFor(a.env.OS, a.env.Arch, ""); err == nil {
		v.Method, v.Version = m.Method, m.Version
	}
	if inst := a.st.Get(t.Name); inst != nil {
		v.Installed, v.InstalledVersion, v.InstalledMethod = true, inst.Version, inst.Method
	}
	return v
}

func (a *app) printTools(tools []*registry.Tool, asJSON bool) error {
	if asJSON {
		views := make([]toolView, len(tools))
		for i, t := range tools {
			views[i] = a.view(t)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(views)
	}
	rows := make([][]string, 0, len(tools))
	for _, t := range tools {
		v := a.view(t)
		status := ui.Dim("-")
		via := v.Method
		if v.Installed {
			status = ui.Green("✓ " + v.InstalledVersion)
			via = v.InstalledMethod
		}
		if via == "" {
			via = ui.Dim("unsupported")
		}
		desc := t.Description
		if t.Status == "unmaintained" {
			desc = "[unmaintained] " + desc
		}
		rows = append(rows, []string{ui.Bold(t.Name), status, via, strings.Join(t.Categories, ","), desc})
	}
	ui.Table(os.Stdout, []string{"TOOL", "INSTALLED", "VIA", "CATEGORIES", "DESCRIPTION"}, rows)
	return nil
}

func (a *app) listCmd() *cobra.Command {
	var installed, asJSON, names, lock bool
	var category string
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the tools ot can install",
		Long: `List the tools ot can install.

--names prints the names alone, one per line. --lock prints the installed
tools each with its version, as "ot install --from" reads them, to set up
another machine with the same tools.`,
		Example: `  ot list
  ot list --installed
  ot list --category domain --names
  ot list --lock > tools.txt`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if (names || lock) && asJSON || names && lock {
				return usageErr(errors.New("use one of --json, --names and --lock"))
			}
			installed = installed || lock
			var tools []*registry.Tool
			for _, t := range a.reg.All() {
				if installed && a.st.Get(t.Name) == nil {
					continue
				}
				if category != "" && !hasFold(t.Categories, category) {
					continue
				}
				tools = append(tools, t)
			}
			if names || lock {
				for _, t := range tools {
					line := t.Name
					// A system package has no version of ot's choosing.
					if inst := a.st.Get(t.Name); lock && inst != nil && inst.Method != registry.System && inst.Version != "" {
						line += "@" + inst.Version
					}
					fmt.Fprintln(cmd.OutOrStdout(), line)
				}
				return nil
			}
			if len(tools) == 0 && !asJSON {
				if installed {
					info("Nothing is installed yet. Try `ot install sherlock`.")
				} else {
					info("No tools match.")
				}
				return nil
			}
			return a.printTools(tools, asJSON)
		},
	}
	cmd.Flags().BoolVarP(&installed, "installed", "i", false, "show only installed tools")
	cmd.Flags().StringVarP(&category, "category", "c", "", "show only tools in a category")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.Flags().BoolVar(&names, "names", false, "print only the names, one per line")
	cmd.Flags().BoolVar(&lock, "lock", false, "print the installed tools as name@version, for `ot install --from`")
	cmd.RegisterFlagCompletionFunc("category", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		if err := a.load(); err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return a.categories(), cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

func (a *app) searchCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "search <words>",
		Short: "Find tools by name, category, target type or description",
		Example: `  ot search email
  ot search subdomain
  ot search secrets git`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			tools := a.reg.Search(strings.Join(args, " "))
			if len(tools) == 0 && !asJSON {
				info("No tools match %q. Run `ot list` to see every tool.", strings.Join(args, " "))
				return nil
			}
			return a.printTools(tools, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func (a *app) infoCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:               "info <tool>",
		Short:             "Show a tool's details and how it would be installed",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.completeTools(false),
		RunE: func(_ *cobra.Command, args []string) error {
			t, err := a.tool(args[0])
			if err != nil {
				return err
			}
			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(a.view(t))
			}
			a.printInfo(t)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func (a *app) printInfo(t *registry.Tool) {
	field := func(k, v string) {
		if v != "" {
			fmt.Printf("%s %s\n", ui.Dim(fmt.Sprintf("%-11s", k)), v)
		}
	}
	fmt.Printf("%s  %s\n\n", ui.Bold(t.Name), t.Description)
	field("Homepage", t.Homepage)
	field("License", t.License)
	field("Categories", strings.Join(t.Categories, ", "))
	field("Targets", strings.Join(t.Inputs, ", "))
	if t.Status != "active" {
		field("Status", ui.Yellow(t.Status))
	}
	if t.ActiveScan {
		field("Scanning", ui.Yellow("active: sends traffic to the target, so you need permission to scan it"))
	}
	field("Notes", t.Notes)

	if inst := a.st.Get(t.Name); inst != nil {
		where := inst.Bin
		if inst.Image != "" {
			where = inst.Image
		}
		field("Installed", fmt.Sprintf("%s via %s  %s", ui.Green(inst.Version), inst.Method, ui.Dim(where)))
	} else {
		field("Installed", "no")
	}

	def, _ := t.MethodFor(a.env.OS, a.env.Arch, "")
	fmt.Printf("\n%s\n", ui.Dim("Install methods"))
	for i := range t.Install {
		m := &t.Install[i]
		detail := m.Version
		switch m.Method {
		case registry.GitHub:
			detail = fmt.Sprintf("%s  github.com/%s", m.Version, m.Repo)
		case registry.UV:
			detail = fmt.Sprintf("%s  Python package %s", m.Version, m.Package)
		case registry.Source:
			detail = fmt.Sprintf("%s  Python source from github.com/%s", m.Version, m.Repo)
		case registry.Docker:
			detail = fmt.Sprintf("%s  image %s", m.Version, m.Image)
		case registry.System:
			detail = "system package manager"
		}
		mark := " "
		note := ""
		switch {
		case m == def:
			mark, note = ui.Green("•"), ui.Dim("  (default here)")
		case !m.Supports(a.env.OS, a.env.Arch):
			note = ui.Dim("  (not available on this platform)")
		}
		fmt.Printf("  %s %-7s %s%s\n", mark, m.Method, detail, note)
	}
}

func hasFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

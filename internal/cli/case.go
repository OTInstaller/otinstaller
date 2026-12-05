package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/cases"
	"github.com/otinstaller/otinstaller/internal/export"
	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/ui"
)

func (a *app) completeCases(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	list, _ := cases.List(paths.Cases())
	names := make([]string, len(list))
	for i, c := range list {
		names[i] = c.Name
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

func (a *app) caseCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "case",
		Aliases: []string{"cases"},
		Short:   "Review and export saved scans",
		Long: `Review and export saved scans.

A scan run with --case <name> is saved under that name. A case collects
every scan of one investigation, and can be exported as a single report.
Cases are stored on this machine only, in ~/.ot/cases.`,
		Example: `  ot scan username johndoe --case acme
  ot scan domain acme.example --case acme
  ot case show acme
  ot case export acme -o acme.html`,
	}

	var listJSON bool
	list := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List saved cases",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			all, err := cases.List(paths.Cases())
			if err != nil {
				return err
			}
			if listJSON {
				if all == nil {
					all = []cases.Summary{}
				}
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(all)
			}
			if len(all) == 0 {
				info("No cases yet. Save a scan into one with `ot scan <kind> <target> --case <name>`.")
				return nil
			}
			var rows [][]string
			for _, c := range all {
				rows = append(rows, []string{ui.Bold(c.Name), fmt.Sprint(c.Scans), fmt.Sprint(c.Findings), c.LastScan.Local().Format("2006-01-02 15:04")})
			}
			ui.Table(os.Stdout, []string{"CASE", "SCANS", "FINDINGS", "LAST SCAN"}, rows)
			return nil
		},
	}
	list.Flags().BoolVar(&listJSON, "json", false, "print JSON")

	var showLimit int
	var showJSON bool
	show := &cobra.Command{
		Use:               "show <case>",
		Short:             "Print every scan in a case",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.completeCases,
		RunE: func(_ *cobra.Command, args []string) error {
			reports, err := cases.Load(paths.Cases(), args[0])
			if err != nil {
				return err
			}
			if showJSON {
				return export.JSON(os.Stdout, reports)
			}
			for i, rep := range reports {
				if i > 0 {
					fmt.Println()
				}
				var tools []string
				for _, t := range rep.Tools {
					tools = append(tools, t.Tool)
				}
				fmt.Printf("%s %s %s\n", ui.Cyan("▸"), ui.Bold(rep.Kind+" "+rep.Target),
					ui.Dim(rep.StartedAt.Local().Format("2006-01-02 15:04")+" · "+strings.Join(tools, ", ")))
				printReport(rep, showLimit)
			}
			return nil
		},
	}
	show.Flags().IntVar(&showLimit, "limit", 50, "rows to show per section; 0 shows everything")
	show.Flags().BoolVar(&showJSON, "json", false, "print JSON")

	var out string
	exp := &cobra.Command{
		Use:               "export <case> -o <file>",
		Short:             "Write a case to an HTML, JSON or CSV file",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.completeCases,
		RunE: func(_ *cobra.Command, args []string) error {
			if out == "" {
				return errors.New("say where to write the export with -o, such as -o " + args[0] + ".html")
			}
			reports, err := cases.Load(paths.Cases(), args[0])
			if err != nil {
				return err
			}
			if err := export.Write(out, "Case: "+args[0], reports); err != nil {
				return err
			}
			info("%s Wrote %d scan(s) to %s", ui.OK(), len(reports), out)
			return nil
		},
	}
	exp.Flags().StringVarP(&out, "output", "o", "", "file to write; the extension picks the format (.html, .json, .csv)")

	remove := &cobra.Command{
		Use:               "remove <case>...",
		Aliases:           []string{"rm"},
		Short:             "Delete cases and their saved scans",
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: a.completeCases,
		RunE: func(_ *cobra.Command, args []string) error {
			failed := 0
			for _, name := range args {
				if err := cases.Remove(paths.Cases(), name); err != nil {
					failed++
					info("%s %v", ui.Fail(), err)
					continue
				}
				info("%s case %s removed", ui.OK(), ui.Bold(name))
			}
			if failed > 0 {
				return &exitError{1}
			}
			return nil
		},
	}

	cmd.AddCommand(list, show, exp, remove)
	return cmd
}

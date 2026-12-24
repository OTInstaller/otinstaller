package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/cases"
	"github.com/otinstaller/otinstaller/internal/export"
	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/scan"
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
  ot case diff acme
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
		Short:             "Write a case to an HTML, Markdown, JSON or CSV file",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.completeCases,
		RunE: func(_ *cobra.Command, args []string) error {
			if out == "" {
				return usageErr(errors.New("say where to write the export with -o, such as -o " + args[0] + ".html"))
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
	exp.Flags().StringVarP(&out, "output", "o", "", "file to write; the extension picks the format (.html, .md, .json, .csv)")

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
				return &exitError{code: 1}
			}
			return nil
		},
	}

	var diffJSON, diffBaseline, diffExit bool
	diff := &cobra.Command{
		Use:   "diff <case> [target]",
		Short: "Show what changed between scans of the same target",
		Long: `Show what changed between scans of the same target.

For every target the case holds more than one scan of, ot compares the
newest scan with the one before it and lists what appeared and what is
gone. --baseline compares with the first scan instead. Name a target to
look at that one alone.

A finding counts as gone only if a tool that had reported it ran to the
end in the newer scan. If those tools failed or were not run, the finding
is listed as not compared.

With --exit-code the command ends with status 1 when something appeared
or is gone, so a scheduled job can act on a change:

  ot scan domain example.com --case watch && ot case diff watch --exit-code`,
		Args:              cobra.RangeArgs(1, 2),
		ValidArgsFunction: a.completeCases,
		RunE: func(_ *cobra.Command, args []string) error {
			reports, err := cases.Load(paths.Cases(), args[0])
			if err != nil {
				return err
			}
			changes, once := caseChanges(reports, diffBaseline)
			if len(args) == 2 {
				changes = onlyTarget(changes, args[1])
				if len(changes) == 0 {
					return usagef("case %s has no two scans of %q to compare; `ot case show %s` lists what it holds", args[0], args[1], args[0])
				}
			}
			changed := 0
			for _, c := range changes {
				if len(c.Added)+len(c.Removed) > 0 {
					changed++
				}
			}
			if diffJSON {
				if changes == nil {
					changes = []caseChange{}
				}
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				if err := enc.Encode(changes); err != nil {
					return err
				}
			} else {
				if len(changes) == 0 {
					info("No target in case %s has been scanned twice yet. Scan one again with --case %s to have something to compare.", args[0], args[0])
					return nil
				}
				for i, c := range changes {
					if i > 0 {
						fmt.Println()
					}
					printChange(c)
				}
				info("")
				info("%d of %d target(s) changed.", changed, len(changes))
				if once > 0 && len(args) == 1 {
					info("%s", ui.Dim(fmt.Sprintf("%d more target(s) have one scan so far.", once)))
				}
			}
			if diffExit && changed > 0 {
				return &exitError{code: 1}
			}
			return nil
		},
	}
	diff.Flags().BoolVar(&diffJSON, "json", false, "print JSON")
	diff.Flags().BoolVar(&diffBaseline, "baseline", false, "compare the newest scan with the first one, not the one before it")
	diff.Flags().BoolVar(&diffExit, "exit-code", false, "end with status 1 if anything appeared or is gone")

	cmd.AddCommand(list, show, diff, exp, remove)
	return cmd
}

// caseChange is how the findings for one target of a case changed between
// two of its scans.
type caseChange struct {
	Kind   string    `json:"kind"`
	Target string    `json:"target"`
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	scan.Change
}

// caseChanges compares, for each target scanned more than once, its newest
// scan with the one before it, or with its first if baseline is set.
// reports are oldest first. once counts the targets with a single scan.
func caseChanges(reports []*scan.Report, baseline bool) (changes []caseChange, once int) {
	scans := map[scan.Ref][]*scan.Report{}
	var order []scan.Ref
	for _, r := range reports {
		ref := scan.Ref{Kind: r.Kind, Target: r.Target}
		if _, seen := scans[ref]; !seen {
			order = append(order, ref)
		}
		scans[ref] = append(scans[ref], r)
	}
	for _, ref := range order {
		list := scans[ref]
		if len(list) < 2 {
			once++
			continue
		}
		older, newer := list[len(list)-2], list[len(list)-1]
		if baseline {
			older = list[0]
		}
		changes = append(changes, caseChange{ref.Kind, ref.Target, older.StartedAt, newer.StartedAt, scan.Diff(older, newer)})
	}
	return changes, once
}

// onlyTarget keeps the changes for one target, however the user wrote it.
func onlyTarget(changes []caseChange, target string) []caseChange {
	var out []caseChange
	for _, c := range changes {
		normal, err := scan.Normalize(c.Kind, target)
		if strings.EqualFold(c.Target, strings.TrimSpace(target)) || (err == nil && normal == c.Target) {
			out = append(out, c)
		}
	}
	return out
}

// describeFinding puts a finding on one line.
func describeFinding(f scan.Finding) string {
	switch {
	case f.Name == "":
		return f.Value
	case f.Type == scan.Fact || f.Type == scan.PhoneInfo:
		return f.Name + ": " + f.Value
	}
	return f.Name + " " + f.Value
}

func printChange(c caseChange) {
	when := func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }
	fmt.Printf("%s %s %s\n", ui.Cyan("▸"), ui.Bold(c.Kind+" "+c.Target), ui.Dim(when(c.From)+" → "+when(c.To)))
	if c.Empty() {
		fmt.Printf("  %s\n", ui.Dim("no changes"))
		return
	}
	width := 0
	for _, f := range append(append([]scan.Finding{}, c.Added...), c.Removed...) {
		width = max(width, len(f.Type))
	}
	line := func(sign string, f scan.Finding) {
		label := strings.ReplaceAll(f.Type, "_", " ")
		fmt.Printf("  %s %-*s  %s  %s\n", sign, width, label, ui.Truncate(describeFinding(f), 90), ui.Dim(strings.Join(f.Sources, ", ")))
	}
	for _, f := range c.Added {
		line(ui.Green("+"), f)
	}
	for _, f := range c.Removed {
		line(ui.Red("-"), f)
	}
	if len(c.Unchecked) > 0 {
		var tools []string
		for _, f := range c.Unchecked {
			for _, s := range f.Sources {
				if !hasFold(tools, s) {
					tools = append(tools, s)
				}
			}
		}
		fmt.Printf("  %s %d finding(s) not compared: %s gave no complete result in the newer scan. --json lists them.\n",
			ui.Yellow("?"), len(c.Unchecked), strings.Join(tools, ", "))
	}
}

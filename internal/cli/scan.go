package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/backend"
	"github.com/otinstaller/otinstaller/internal/cases"
	"github.com/otinstaller/otinstaller/internal/export"
	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/scan"
	"github.com/otinstaller/otinstaller/internal/ui"
)

func (a *app) scanCmd() *cobra.Command {
	var (
		tools   []string
		asJSON  bool
		install bool
		timeout time.Duration
		limit   int
		// caseName and output say where to keep the report.
		caseName string
		output   string
	)
	cmd := &cobra.Command{
		Use:   "scan <username|email|domain|phone> <target>",
		Short: "Run several tools against one target and merge the results",
		Long: `Run several tools against one target and merge the results.

ot starts every tool that handles the target kind at the same time, reads
each one's output, and lists every finding once with the tools that
reported it.

  username   sherlock, maigret, socialscan
  email      holehe, socialscan
  domain     subfinder, theharvester   (dnstwist with --tools)
  phone      phoneinfoga`,
		Example: `  ot scan username johndoe
  ot scan email jane@example.com --json
  ot scan domain example.com --tools subfinder,dnstwist
  ot scan phone +14155550100`,
		Args: cobra.ExactArgs(2),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) == 0 {
				return scan.Kinds, cobra.ShellCompDirectiveNoFileComp
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			kind := strings.ToLower(args[0])
			target, err := scan.Normalize(kind, args[1])
			if err != nil {
				return err
			}
			adapters, err := scan.For(kind, tools)
			if err != nil {
				return err
			}
			// Check where results will go before spending minutes scanning.
			if caseName != "" {
				if err := cases.ValidName(caseName); err != nil {
					return err
				}
			}
			if output != "" && !hasFold(export.Formats, filepath.Ext(output)) && !strings.EqualFold(filepath.Ext(output), ".htm") {
				return fmt.Errorf("cannot tell the format of %q: use a name ending in %s", output, strings.Join(export.Formats, ", "))
			}
			adapters, err = a.readyAdapters(cmd.Context(), adapters, install)
			if err != nil {
				return err
			}

			runner, err := a.scanRunner(adapters)
			if err != nil {
				return err
			}
			names := make([]string, len(adapters))
			for i, ad := range adapters {
				names[i] = ad.Tool
			}
			info("%s Scanning %s %s with %s", ui.Cyan("→"), kind, ui.Bold(target), strings.Join(names, ", "))

			// One progress line stays live while tools run; it is cleared
			// and redrawn around each tool's result line.
			remaining := append([]string(nil), names...)
			stop := ui.Spin("running " + strings.Join(remaining, ", "))
			onDone := func(r scan.ToolResult) {
				stop()
				printToolResult(r)
				for i, n := range remaining {
					if n == r.Tool {
						remaining = append(remaining[:i], remaining[i+1:]...)
						break
					}
				}
				stop = func() {}
				if len(remaining) > 0 {
					stop = ui.Spin("running " + strings.Join(remaining, ", "))
				}
			}
			start := time.Now()
			rep := scan.Run(cmd.Context(), kind, target, adapters, runner, timeout, onDone)
			stop()

			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				if err := enc.Encode(rep); err != nil {
					return err
				}
			} else {
				printReport(rep, limit)
			}
			info("")
			if caseName != "" {
				if _, err := cases.Save(paths.Cases(), caseName, rep); err != nil {
					return fmt.Errorf("saving to case %s: %w", caseName, err)
				}
				info("%s Saved to case %s", ui.OK(), ui.Bold(caseName))
			}
			if output != "" {
				if err := export.Write(output, fmt.Sprintf("%s scan: %s", kind, target), []*scan.Report{rep}); err != nil {
					return err
				}
				info("%s Wrote %s", ui.OK(), output)
			}

			succeeded := 0
			for _, t := range rep.Tools {
				if t.Status == scan.OK {
					succeeded++
				}
			}
			info("%d finding(s) from %d of %d tool(s) in %s", len(rep.Findings), succeeded, len(rep.Tools), time.Since(start).Round(time.Second))
			if cmd.Context().Err() != nil {
				return errors.New("interrupted; the results above are partial")
			}
			if succeeded == 0 && len(rep.Findings) == 0 {
				return &exitError{1} // each failure is already printed
			}
			return nil
		},
	}
	cmd.Flags().StringSliceVarP(&tools, "tools", "t", nil, "comma-separated tools to use instead of the defaults")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the full report as JSON")
	cmd.Flags().BoolVar(&install, "install", false, "install any tools the scan needs without asking")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "how long each tool may run")
	cmd.Flags().IntVar(&limit, "limit", 50, "rows to show per section; 0 shows everything")
	cmd.Flags().StringVar(&caseName, "case", "", "also save the report into this case (see `ot case`)")
	cmd.Flags().StringVarP(&output, "output", "o", "", "also write the report to a file: .html, .json or .csv")
	cmd.RegisterFlagCompletionFunc("case", a.completeCases)
	cmd.RegisterFlagCompletionFunc("tools", func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		var names []string
		for _, ad := range scan.Adapters {
			if len(args) == 0 || ad.Supports(strings.ToLower(args[0])) {
				names = append(names, ad.Tool)
			}
		}
		return names, cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

// readyAdapters drops the adapters whose tool cannot be used, offering to
// install the missing ones first.
func (a *app) readyAdapters(ctx context.Context, adapters []*scan.Adapter, install bool) ([]*scan.Adapter, error) {
	var missing []string
	for _, ad := range adapters {
		if a.st.Get(ad.Tool) == nil {
			missing = append(missing, ad.Tool)
		}
	}
	if len(missing) > 0 {
		list := strings.Join(missing, ", ")
		switch {
		case install || a.yes:
		case a.env.Interactive:
			ok, err := ui.Confirm(fmt.Sprintf("This scan uses %s, which %s not installed. Install now?", list, plural(len(missing), "is", "are")))
			if err != nil {
				return nil, err
			}
			install = ok
		}
		if install || a.yes {
			for _, name := range missing {
				if _, err := a.install(ctx, name, installOpts{}); err != nil {
					info("%s %v", ui.Fail(), err)
				}
			}
		} else {
			info("%s Skipping %s (not installed). Add --install, or run `ot install %s`.", ui.Warn(), list, strings.Join(missing, " "))
		}
	}

	var ready []*scan.Adapter
	for _, ad := range adapters {
		inst := a.st.Get(ad.Tool)
		switch {
		case inst == nil:
		case inst.Method == registry.Docker && ad.NeedsDir:
			info("%s Skipping %s: it is installed with Docker, and scans need its result files. Reinstall with `ot install %s --force --method uv`.", ui.Warn(), ad.Tool, ad.Tool)
		default:
			ready = append(ready, ad)
		}
	}
	if len(ready) == 0 {
		return nil, errors.New("none of the tools for this scan are installed")
	}
	return ready, nil
}

// scanRunner runs an installed tool with its output captured.
func (a *app) scanRunner(adapters []*scan.Adapter) (scan.Runner, error) {
	// Output is captured, so no tool gets a terminal.
	env := *a.env
	env.Interactive = false
	// Stored API keys are read once, before the tools start in parallel.
	keys := map[string][]string{}
	for _, ad := range adapters {
		if t, ok := a.reg.Get(ad.Tool); ok {
			k, err := a.toolEnv(t)
			if err != nil {
				return nil, err
			}
			keys[ad.Tool] = k
		}
	}
	return func(ctx context.Context, tool string, args []string, dir string) ([]byte, []byte, error) {
		inst := a.st.Get(tool)
		b, err := backend.For(inst.Method, &env)
		if err != nil {
			return nil, nil, err
		}
		c, err := b.Command(inst, args)
		if err != nil {
			return nil, nil, err
		}
		cmd := exec.CommandContext(ctx, c.Path, c.Args[1:]...)
		cmd.Dir = dir
		// Python tools default to the console code page on Windows and
		// crash on site names outside it once output is a pipe.
		cmd.Env = append(os.Environ(), "NO_COLOR=1", "PYTHONUTF8=1", "PYTHONIOENCODING=utf-8")
		cmd.Env = append(cmd.Env, keys[tool]...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		// Do not wait forever on a grandchild that keeps the pipes open.
		cmd.WaitDelay = 5 * time.Second
		err = cmd.Run()
		return stdout.Bytes(), stderr.Bytes(), err
	}, nil
}

func printToolResult(r scan.ToolResult) {
	took := ui.Dim((time.Duration(r.DurationMS) * time.Millisecond).Round(time.Second).String())
	found := fmt.Sprintf("%d found", r.Findings)
	note := ""
	if r.Note != "" {
		note = "  " + ui.Dim("("+r.Note+")")
	}
	switch r.Status {
	case scan.OK:
		info("  %s %-13s %-12s %s%s", ui.OK(), r.Tool, found, took, note)
	case scan.TimedOut:
		info("  %s %-13s %-12s %s  %s", ui.Warn(), r.Tool, found, took, ui.Yellow(r.Error))
	case scan.Cancelled:
		info("  %s %-13s %-12s %s  %s", ui.Warn(), r.Tool, found, took, ui.Yellow("interrupted"))
	default:
		info("  %s %-13s %s  %s", ui.Fail(), r.Tool, ui.Red("failed"), r.Error)
	}
}

// section describes how one type of finding is tabulated.
type section struct {
	title   string
	headers []string
	row     func(f scan.Finding) []string
}

var sections = map[string]section{
	scan.Account: {"Accounts", []string{"SITE", "URL", "FOUND BY", "PROFILE"}, func(f scan.Finding) []string {
		return []string{f.Name, f.Value, by(f), profile(f)}
	}},
	scan.Registration: {"Registered on", []string{"SITE", "DOMAIN", "FOUND BY", "RECOVERY HINTS"}, func(f scan.Finding) []string {
		return []string{f.Name, f.Value, by(f), details(f, "recovery_email", "recovery_phone", "other")}
	}},
	scan.Subdomain: {"Subdomains", []string{"SUBDOMAIN", "FOUND BY", "IP"}, func(f scan.Finding) []string {
		return []string{f.Value, by(f), f.Details["ip"]}
	}},
	scan.EmailAddr: {"Email addresses", []string{"EMAIL", "FOUND BY"}, func(f scan.Finding) []string {
		return []string{f.Value, by(f)}
	}},
	scan.IP: {"IP addresses", []string{"IP", "FOUND BY"}, func(f scan.Finding) []string {
		return []string{f.Value, by(f)}
	}},
	scan.Lookalike: {"Registered look-alike domains", []string{"DOMAIN", "TECHNIQUE", "IP", "MAIL SERVER"}, func(f scan.Finding) []string {
		return []string{f.Value, f.Details["technique"], f.Details["ip"], f.Details["mail"]}
	}},
	scan.PhoneInfo: {"Number details", []string{"FIELD", "VALUE", "SCANNER"}, func(f scan.Finding) []string {
		return []string{f.Name, f.Value, f.Details["scanner"]}
	}},
}

var sectionOrder = []string{scan.Account, scan.Registration, scan.Subdomain, scan.EmailAddr, scan.IP, scan.Lookalike, scan.PhoneInfo}

func by(f scan.Finding) string { return strings.Join(f.Sources, ", ") }

// profile picks the details that identify a person out of what a tool
// read from a profile page.
func profile(f scan.Finding) string {
	return details(f, "fullname", "name", "location", "country", "bio")
}

func details(f scan.Finding, keys ...string) string {
	var parts []string
	for _, k := range keys {
		// Skip values a tool dumped as a raw data structure.
		if v := f.Details[k]; v != "" && !strings.HasPrefix(v, "{") && !strings.HasPrefix(v, "[") {
			parts = append(parts, strings.Join(strings.Fields(v), " "))
		}
	}
	return strings.Join(parts, " · ")
}

// printReport prints one table per type of finding.
func printReport(rep *scan.Report, limit int) {
	byType := map[string][]scan.Finding{}
	for _, f := range rep.Findings {
		byType[f.Type] = append(byType[f.Type], f)
	}
	if len(rep.Findings) == 0 {
		fmt.Println("\nNo findings.")
		return
	}
	for _, typ := range sectionOrder {
		list := byType[typ]
		if len(list) == 0 {
			continue
		}
		sec := sections[typ]
		shown := list
		if limit > 0 && len(list) > limit {
			shown = list[:limit]
		}
		rows := make([][]string, len(shown))
		for i, f := range shown {
			rows[i] = sec.row(f)
		}
		headers, rows := dropEmptyColumns(sec.headers, rows)
		fmt.Printf("\n%s %s\n", ui.Bold(sec.title), ui.Dim(fmt.Sprintf("(%d)", len(list))))
		ui.Table(os.Stdout, headers, rows)
		if len(shown) < len(list) {
			fmt.Println(ui.Dim(fmt.Sprintf("… %d more. Show all with --limit 0, or use --json.", len(list)-len(shown))))
		}
	}
	if links := byType[scan.SearchLink]; len(links) > 0 {
		groups := map[string]int{}
		for _, f := range links {
			groups[strings.ToLower(f.Name)]++
		}
		var parts []string
		for g, n := range groups {
			parts = append(parts, fmt.Sprintf("%s %d", g, n))
		}
		sort.Strings(parts)
		fmt.Printf("\n%s %s\n%s\n", ui.Bold("Prepared web searches"), ui.Dim(fmt.Sprintf("(%d)", len(links))),
			ui.Dim(strings.Join(parts, ", ")+". List the URLs with --json."))
	}
}

// dropEmptyColumns removes trailing optional columns no row has a value for.
func dropEmptyColumns(headers []string, rows [][]string) ([]string, [][]string) {
	keep := make([]bool, len(headers))
	for i := range headers {
		for _, r := range rows {
			if r[i] != "" {
				keep[i] = true
				break
			}
		}
	}
	keep[0] = true
	var h []string
	for i, k := range keep {
		if k {
			h = append(h, headers[i])
		}
	}
	out := make([][]string, len(rows))
	for ri, r := range rows {
		for i, k := range keep {
			if k {
				out[ri] = append(out[ri], r[i])
			}
		}
	}
	return h, out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

// scanTarget is one thing to scan.
type scanTarget struct {
	kind, target string
	// also is a second kind the target's form fits, when ot chose the kind.
	also string
}

// scanTargets works out what to scan from the command's arguments and the
// lines of a targets file. A first argument that names a kind applies to
// every target; without one, each target's kind is read from its form.
func scanTargets(args, lines []string) ([]scanTarget, error) {
	kind := ""
	if len(args) > 0 && scan.IsKind(strings.ToLower(args[0])) {
		kind, args = strings.ToLower(args[0]), args[1:]
	}
	raw := append(append([]string{}, args...), lines...)
	if len(raw) == 0 {
		if kind != "" {
			return nil, fmt.Errorf("name %s to scan after %q. To scan a username spelled %q, run `ot scan username %s`", scan.Noun(kind), kind, kind, kind)
		}
		return nil, errors.New("name a target to scan, such as `ot scan johndoe` or `ot scan example.com`")
	}
	var out []scanTarget
	seen := map[string]bool{}
	for _, r := range raw {
		t := scanTarget{kind: kind}
		var err error
		if kind == "" {
			if t.kind, t.also, err = scan.Detect(r); err != nil {
				return nil, err
			}
		}
		if t.target, err = scan.Normalize(t.kind, r); err != nil {
			return nil, err
		}
		if k := t.kind + "\x00" + t.target; !seen[k] {
			seen[k] = true
			out = append(out, t)
		}
	}
	return out, nil
}

// readTargets reads one target per line from a file, or from in when path
// is "-". Blank lines and lines starting with # are skipped.
func readTargets(path string, in io.Reader) ([]string, error) {
	return readList(path, in, "targets")
}

// readList reads one item per line, as readTargets does. what names the
// items, for the error messages.
func readList(path string, in io.Reader, what string) ([]string, error) {
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		in = f
	}
	var out []string
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\uFEFF"))
		if line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading %s from %s: %w", what, path, err)
	}
	if len(out) == 0 {
		where := path
		if path == "-" {
			where = "standard input"
		}
		return nil, fmt.Errorf("%s holds no %s", where, what)
	}
	return out, nil
}

// scanKindsHelp lists the tools that scan each kind, for help texts.
func scanKindsHelp() string {
	var b strings.Builder
	for _, kind := range scan.Kinds {
		defaults, optional := scan.Tools(kind)
		fmt.Fprintf(&b, "  %-10s %s", kind, strings.Join(defaults, ", "))
		if len(optional) > 0 {
			fmt.Fprintf(&b, "   (%s with --tools)", strings.Join(optional, ", "))
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func (a *app) scanCmd() *cobra.Command {
	var (
		tools   []string
		asJSON  bool
		install bool
		timeout time.Duration
		limit   int
		file    string
		// pivot also scans what the scans find, up to pivotLimit targets.
		pivot      bool
		pivotLimit int
		// caseName and output say where to keep the report.
		caseName string
		output   string
	)
	cmd := &cobra.Command{
		Use:   "scan [kind] <target>...",
		Short: "Run several tools against a target and merge the results",
		Long: `Run several tools against a target and merge the results.

ot starts every tool that handles the target kind at the same time, reads
each one's output, and lists every finding once with the tools that
reported it.

` + scanKindsHelp() + `

ot reads the kind from the target's form. Name it first to be explicit, as
in "ot scan username john.doe", which would otherwise read as a domain.
Several targets are scanned one after another; --file reads them from a
file, one per line.

With --pivot, ot goes one step further: it scans the email addresses, IP
addresses and related host names a scan found, each with the default tools
for its kind. What those scans find is not followed again.

The tools for a url connect to it. So do httpx, tlsx and wafw00f wherever
they are used. Everything else looks the target up in public sources.

` + proxyHelp,
		Example: `  ot scan johndoe
  ot scan jane@example.com --json
  ot scan domain example.com --tools subfinder,dnstwist
  ot scan 203.0.113.7 https://example.com/login
  ot scan --file targets.txt --case acme -o acme.html
  ot scan example.com --pivot
  ot scan johndoe --tor`,
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) == 0 {
				return scan.Kinds, cobra.ShellCompDirectiveNoFileComp
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			var lines []string
			if file != "" {
				var err error
				if lines, err = readTargets(file, cmd.InOrStdin()); err != nil {
					return usageErr(err)
				}
			}
			targets, err := scanTargets(args, lines)
			if err != nil {
				// No target, or one ot cannot read: the user's to put right.
				return usageErr(err)
			}
			if err := a.useProxy(cmd); err != nil {
				return err
			}
			// The tools for each kind of target in this run.
			byKind := map[string][]*scan.Adapter{}
			var wanted []*scan.Adapter
			for _, t := range targets {
				if _, done := byKind[t.kind]; done {
					continue
				}
				adapters, err := scan.For(t.kind, tools)
				if err != nil {
					// The tools asked for may show that the kind was misread.
					if t.also != "" {
						return usagef("%w. %s was read as %s; to scan it as %s, run `ot scan %s %s`", err, t.target, scan.Noun(t.kind), scan.Noun(t.also), t.also, t.target)
					}
					return usageErr(err)
				}
				byKind[t.kind] = adapters
				wanted = append(wanted, adapters...)
			}
			// What the scans may lead to is scanned with the default tools
			// for its kind, which only look a target up.
			asked := map[string]bool{}
			for kind := range byKind {
				asked[kind] = true
			}
			if pivot {
				for kind := range asked {
					for _, next := range scan.PivotKinds(kind) {
						if _, done := byKind[next]; !done {
							byKind[next], _ = scan.For(next, nil)
							wanted = append(wanted, byKind[next]...)
						}
					}
				}
			}
			// Check where results will go before spending minutes scanning.
			if caseName != "" {
				if err := cases.ValidName(caseName); err != nil {
					return usageErr(err)
				}
			}
			if output != "" && !hasFold(export.Formats, filepath.Ext(output)) && !strings.EqualFold(filepath.Ext(output), ".htm") {
				return usagef("cannot tell the format of %q: use a name ending in %s", output, strings.Join(export.Formats, ", "))
			}
			ready, err := a.readyAdapters(cmd.Context(), wanted, install)
			if err != nil {
				return err
			}
			var used []*scan.Adapter
			for _, kind := range scan.Kinds {
				adapters, wanted := byKind[kind]
				if !wanted {
					continue
				}
				kept := adapters[:0:0]
				for _, ad := range adapters {
					if ready[ad.Tool] {
						kept = append(kept, ad)
					}
				}
				switch {
				case len(kept) > 0:
					byKind[kind] = kept
					used = append(used, kept...)
				case asked[kind]:
					return a.noTools("that scan " + scan.Noun(kind))
				default:
					// Only a pivot would have used them; the run goes on without.
					delete(byKind, kind)
				}
			}
			if err := a.warnActive(used); err != nil {
				return err
			}
			names := make([]string, len(used))
			for i, ad := range used {
				names[i] = ad.Tool
			}
			a.proxyNotice(names...)
			runner, err := a.scanRunner(used)
			if err != nil {
				return err
			}

			// The targets asked for come first; what they lead to joins the
			// end of the queue, and is not followed any further.
			type job struct {
				scanTarget
				parent *scan.Ref
			}
			var queue []job
			queued := map[scan.Ref]bool{}
			for _, t := range targets {
				queue = append(queue, job{scanTarget: t})
				queued[scan.Ref{Kind: t.kind, Target: t.target}] = true
			}
			several := len(targets) > 1 || pivot
			pivots, passedOver := 0, 0

			start := time.Now()
			var reports []*scan.Report
			findings, worked := 0, false
			for i := 0; i < len(queue); i++ {
				t := queue[i]
				if cmd.Context().Err() != nil {
					break
				}
				if i > 0 {
					info("")
				}
				rep := a.scanOne(cmd.Context(), t.scanTarget, t.parent, byKind[t.kind], runner, timeout)
				rep.Parent = t.parent
				rep.Proxied = a.proxy != nil
				a.noteScan(rep)
				reports = append(reports, rep)
				findings += len(rep.Findings)
				if pivot && t.parent == nil {
					for _, next := range scan.Pivots(rep) {
						switch {
						case queued[next] || len(byKind[next.Kind]) == 0:
						case pivots >= pivotLimit:
							passedOver++
						default:
							pivots++
							queued[next] = true
							queue = append(queue, job{scanTarget{kind: next.Kind, target: next.Target}, &scan.Ref{Kind: t.kind, Target: t.target}})
						}
					}
				}
				if !asJSON {
					if several {
						fmt.Printf("\n%s %s\n", ui.Cyan("▸"), ui.Bold(t.kind+" "+t.target))
					}
					printReport(rep, limit)
				}
				succeeded := 0
				for _, tr := range rep.Tools {
					if tr.Status == scan.OK {
						succeeded++
					}
				}
				worked = worked || succeeded > 0 || len(rep.Findings) > 0
				info("")
				info("%d finding(s) from %d of %d tool(s) in %s", len(rep.Findings), succeeded, len(rep.Tools),
					(time.Duration(maxDuration(rep)) * time.Millisecond).Round(time.Second))
				// Saved as it finishes, so an interrupted run keeps the scans it completed.
				if caseName != "" {
					if _, err := cases.Save(paths.Cases(), caseName, rep); err != nil {
						return fmt.Errorf("saving to case %s: %w", caseName, err)
					}
				}
			}

			if asJSON {
				// A run that can hold several scans always prints a list, so
				// that what reads it need not handle two shapes.
				write := export.JSON
				if several {
					write = export.JSONList
				}
				if err := write(os.Stdout, reports); err != nil {
					return err
				}
			}
			if several {
				info("")
				info("%d finding(s) across %d of %d target(s) in %s", findings, len(reports), len(queue), time.Since(start).Round(time.Second))
			}
			if passedOver > 0 {
				info("%s %d more finding(s) could be scanned. Raise --pivot-limit (now %d) to follow them.", ui.Dim("-"), passedOver, pivotLimit)
			}
			if caseName != "" && len(reports) > 0 {
				info("%s Saved %d scan(s) to case %s", ui.OK(), len(reports), ui.Bold(caseName))
			}
			if output != "" && len(reports) > 0 {
				title := fmt.Sprintf("%s scan: %s", targets[0].kind, targets[0].target)
				if len(reports) > 1 {
					title = fmt.Sprintf("Scan of %d targets", len(reports))
				}
				if err := export.Write(output, title, reports); err != nil {
					return err
				}
				info("%s Wrote %s", ui.OK(), output)
			}
			if cmd.Context().Err() != nil {
				return &kindError{"cancelled", errors.New("interrupted; the results above are partial")}
			}
			if !worked {
				return &exitError{code: 1} // each failure is already printed
			}
			return nil
		},
	}
	cmd.Flags().StringSliceVarP(&tools, "tools", "t", nil, "comma-separated tools to use instead of the defaults")
	cmd.Flags().StringVarP(&file, "file", "f", "", "read more targets from this file, one per line (\"-\" reads standard input)")
	cmd.Flags().BoolVar(&pivot, "pivot", false, "also scan the email addresses, IP addresses and host names the scans find")
	cmd.Flags().IntVar(&pivotLimit, "pivot-limit", 10, "most targets --pivot may add")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the full report as JSON; several targets print an array")
	cmd.Flags().BoolVar(&install, "install", false, "install any tools the scan needs without asking")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "how long each tool may run")
	cmd.Flags().IntVar(&limit, "limit", 50, "rows to show per section; 0 shows everything")
	cmd.Flags().StringVar(&caseName, "case", "", "also save the report into this case (see `ot case`)")
	cmd.Flags().StringVarP(&output, "output", "o", "", "also write the report to a file: .html, .md, .json or .csv")
	proxyFlags(cmd)
	cmd.RegisterFlagCompletionFunc("case", a.completeCases)
	cmd.RegisterFlagCompletionFunc("tools", func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		var names []string
		for _, ad := range scan.Adapters {
			if (len(args) == 0 || !scan.IsKind(strings.ToLower(args[0])) || ad.Supports(strings.ToLower(args[0]))) && !hasFold(names, ad.Tool) {
				names = append(names, ad.Tool)
			}
		}
		return names, cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

// maxDuration is how long a scan took: its tools run side by side, so
// that is the time of the slowest.
func maxDuration(rep *scan.Report) int64 {
	var ms int64
	for _, t := range rep.Tools {
		ms = max(ms, t.DurationMS)
	}
	return ms
}

// scanOne scans one target, showing each tool's result as it finishes.
// parent, if set, is the scan that led to this target.
func (a *app) scanOne(ctx context.Context, t scanTarget, parent *scan.Ref, adapters []*scan.Adapter, runner scan.Runner, timeout time.Duration) *scan.Report {
	names := make([]string, len(adapters))
	for i, ad := range adapters {
		names[i] = ad.Tool
	}
	info("%s Scanning %s %s with %s", ui.Cyan("→"), t.kind, ui.Bold(t.target), strings.Join(names, ", "))
	if parent != nil {
		info("  %s", ui.Dim(fmt.Sprintf("Found by the scan of %s %s.", parent.Kind, parent.Target)))
	}
	if t.also != "" {
		info("  %s", ui.Dim(fmt.Sprintf("Read as %s. To scan it as %s, run `ot scan %s %s`.", scan.Noun(t.kind), scan.Noun(t.also), t.also, t.target)))
	}

	// One progress line stays live while tools run; it is cleared and
	// redrawn around each tool's result line.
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
	rep := scan.Run(ctx, t.kind, t.target, adapters, runner, timeout, onDone)
	stop()
	return rep
}

// usable sorts the adapters of a scan into those whose tool can run it
// now, the tools that are not installed, and the tools that are installed
// in a way a scan cannot use, with the reason.
func (a *app) usable(adapters []*scan.Adapter) (ready []*scan.Adapter, missing []string, unusable map[string]string) {
	unusable = map[string]string{}
	for _, ad := range adapters {
		inst := a.st.Get(ad.Tool)
		// Asked first, so that ot does not offer to install a tool it would
		// then leave out.
		why := a.proxyBlock(ad.Tool)
		switch {
		case why != "":
			unusable[ad.Tool] = "it would not go through the proxy, because " + why
		case inst == nil:
			if !hasFold(missing, ad.Tool) {
				missing = append(missing, ad.Tool)
			}
		case inst.Method == registry.Docker && ad.NeedsDir:
			unusable[ad.Tool] = fmt.Sprintf("it is installed with Docker, and scans need its result files. Reinstall with `ot install %s --force --method uv`", ad.Tool)
		default:
			ready = append(ready, ad)
		}
	}
	return ready, missing, unusable
}

// readyAdapters reports which of the adapters' tools can be used, offering
// to install the missing ones first.
func (a *app) readyAdapters(ctx context.Context, adapters []*scan.Adapter, install bool) (map[string]bool, error) {
	_, missing, _ := a.usable(adapters)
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
			var run installRun
			for _, name := range missing {
				if _, err := a.install(ctx, name, installOpts{}); err != nil {
					if ctx.Err() != nil {
						return nil, &kindError{"cancelled", errors.New("interrupted")}
					}
					run.fail(name, err)
				}
			}
			if len(run.skipped) > 0 {
				info("%s Not tried, for a reason given above: %s", ui.Dim("-"), strings.Join(run.skipped, ", "))
			}
		} else {
			info("%s Skipping %s (not installed). Add --install, or run `ot install %s`.", ui.Warn(), list, strings.Join(missing, " "))
		}
	}

	ready, _, unusable := a.usable(adapters)
	for _, ad := range adapters {
		if why, ok := unusable[ad.Tool]; ok {
			info("%s Skipping %s: %s.", ui.Warn(), ad.Tool, why)
			delete(unusable, ad.Tool)
		}
	}
	if len(ready) == 0 {
		return nil, a.noTools("for this scan")
	}
	names := map[string]bool{}
	for _, ad := range ready {
		names[ad.Tool] = true
	}
	return names, nil
}

// noTools is the error for a scan left with no tool to run. which finishes
// "the tools ...".
func (a *app) noTools(which string) error {
	if a.proxy != nil {
		return &kindError{"not_installed", fmt.Errorf("none of the tools %s are both installed and able to go through the proxy", which)}
	}
	return &kindError{"not_installed", fmt.Errorf("none of the tools %s are installed", which)}
}

// activeTools names the tools among the adapters that send traffic to
// their target.
func (a *app) activeTools(adapters []*scan.Adapter) []string {
	var names []string
	for _, ad := range adapters {
		if t, ok := a.reg.Get(ad.Tool); ok && t.ActiveScan && !hasFold(names, ad.Tool) {
			names = append(names, ad.Tool)
		}
	}
	return names
}

// warnActive shows the authorisation notice for the tools of a scan that
// send traffic to the target, once per tool, as `ot run` does.
func (a *app) warnActive(adapters []*scan.Adapter) error {
	var fresh []string
	for _, name := range a.activeTools(adapters) {
		if !a.st.Acked(name) {
			fresh = append(fresh, name)
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	info("%s %s %s traffic to the target. Only scan systems you own or have written permission to test.",
		ui.Warn(), ui.Bold(strings.Join(fresh, ", ")), plural(len(fresh), "sends", "send"))
	info("  %s", ui.Dim("This notice is shown once per tool."))
	for _, name := range fresh {
		if err := a.st.Ack(name); err != nil {
			return err
		}
	}
	return nil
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
	return func(ctx context.Context, tool string, args []string, dir string, stdin []byte) ([]byte, []byte, error) {
		inst := a.st.Get(tool)
		environ := os.Environ()
		if a.proxy != nil {
			// The callers leave such a tool out; this is the last check
			// before a process starts.
			if why := a.proxyBlock(tool); why != "" {
				return nil, nil, a.proxyRefusal(tool, why)
			}
			args = a.proxy.Args(tool, args)
			environ = a.proxy.Environ(tool, environ)
		}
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
		cmd.Env = append(environ, "NO_COLOR=1", "PYTHONUTF8=1", "PYTHONIOENCODING=utf-8")
		cmd.Env = append(cmd.Env, keys[tool]...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if len(stdin) > 0 {
			cmd.Stdin = bytes.NewReader(stdin)
		}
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
	headers []string
	row     func(f scan.Finding) []string
}

var sections = map[string]section{
	scan.Account: {[]string{"SITE", "URL", "FOUND BY", "PROFILE"}, func(f scan.Finding) []string {
		return []string{f.Name, f.Value, by(f), profile(f)}
	}},
	scan.Registration: {[]string{"SITE", "DOMAIN", "FOUND BY", "RECOVERY HINTS"}, func(f scan.Finding) []string {
		return []string{f.Name, f.Value, by(f), details(f, "recovery_email", "recovery_phone", "other")}
	}},
	scan.Fact: {[]string{"FIELD", "VALUE", "FOUND BY", "NOTES"}, func(f scan.Finding) []string {
		return []string{f.Name, cell(f.Value), by(f), details(f, "problem", "warnings", "maker")}
	}},
	scan.Technology: {[]string{"TECHNOLOGY", "VERSION", "FOUND BY"}, func(f scan.Finding) []string {
		return []string{f.Value, f.Details["version"], by(f)}
	}},
	scan.DNSRecord: {[]string{"TYPE", "VALUE", "FOUND BY", "ADDRESS"}, func(f scan.Finding) []string {
		return []string{f.Name, cell(f.Value), by(f), f.Details["ip"]}
	}},
	scan.Hostname: {[]string{"HOST", "FOUND BY", "FROM"}, func(f scan.Finding) []string {
		return []string{f.Value, by(f), f.Details["from"]}
	}},
	scan.Subdomain: {[]string{"SUBDOMAIN", "FOUND BY", "IP"}, func(f scan.Finding) []string {
		return []string{f.Value, by(f), f.Details["ip"]}
	}},
	scan.EmailAddr: {[]string{"EMAIL", "FOUND BY"}, func(f scan.Finding) []string {
		return []string{f.Value, by(f)}
	}},
	scan.IP: {[]string{"IP", "FOUND BY"}, func(f scan.Finding) []string {
		return []string{f.Value, by(f)}
	}},
	scan.Lookalike: {[]string{"DOMAIN", "TECHNIQUE", "IP", "MAIL SERVER"}, func(f scan.Finding) []string {
		return []string{f.Value, f.Details["technique"], f.Details["ip"], f.Details["mail"]}
	}},
	scan.PhoneInfo: {[]string{"FIELD", "VALUE", "SCANNER"}, func(f scan.Finding) []string {
		return []string{f.Name, f.Value, f.Details["scanner"]}
	}},
}

// cell shortens a value that would push the columns after it off the
// screen, such as a long TXT record. Exports and --json keep it whole.
func cell(s string) string { return ui.Truncate(s, 72) }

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
	for _, typ := range scan.Types {
		list := byType[typ]
		sec, tabulated := sections[typ]
		if len(list) == 0 || !tabulated {
			continue
		}
		shown := list
		if limit > 0 && len(list) > limit {
			shown = list[:limit]
		}
		rows := make([][]string, len(shown))
		for i, f := range shown {
			rows[i] = sec.row(f)
		}
		headers, rows := dropEmptyColumns(sec.headers, rows)
		fmt.Printf("\n%s %s\n", ui.Bold(scan.Title(typ)), ui.Dim(fmt.Sprintf("(%d)", len(list))))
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

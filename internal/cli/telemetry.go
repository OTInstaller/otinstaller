package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/mcp"
	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/scan"
	"github.com/otinstaller/otinstaller/internal/telemetry"
	"github.com/otinstaller/otinstaller/internal/ui"
)

func (a *app) telemetryCmd(version string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "telemetry [status|show|on|off]",
		Short: "See or change what ot reports about its own use",
		Long: `See or change what ot reports about its own use.

ot reports which of its commands ran and whether they worked, which tools
were installed, updated and removed, how each tool did in a scan, which
installed tools no longer start, and, when an AI agent uses "ot mcp", which
of its MCP tools were called. If ot itself crashes it reports where in its
own code.

A report never holds a target, an argument, a file name, any output or an
error message. It carries a random id for this copy of ot, which tells one
install from another and is made from random bytes alone, and nothing else
about you or this machine. A run that was asked to use a proxy or Tor
reports nothing at all. https://otinstaller.com/privacy/ has the details.

  ot telemetry          show whether reports are on, the id of this copy of
                        ot, and what a report looks like
  ot telemetry show     print the reports that are waiting to be sent
  ot telemetry off      turn reports off, and delete the id and the reports
                        that are waiting
  ot telemetry on       turn them back on, under a new id

OT_TELEMETRY=off or DO_NOT_TRACK=1 in the environment also turns them off.`,
		Args:      cobra.MaximumNArgs(1),
		ValidArgs: []string{"status", "show", "on", "off"},
		RunE: func(cmd *cobra.Command, args []string) error {
			path, queue := paths.Telemetry(), paths.TelemetryQueue()
			switch strings.Join(args, "") {
			case "show":
				waiting := telemetry.Waiting(queue)
				for _, line := range waiting {
					fmt.Println(line)
				}
				info("%d report(s) waiting to be sent to %s", len(waiting), telemetry.URL())
				return nil
			case "on", "off":
				if err := telemetry.SetEnabled(path, args[0] == "on"); err != nil {
					return err
				}
				if args[0] == "off" {
					telemetry.Clear(queue)
				}
				fallthrough
			case "", "status":
				on, reason := telemetry.Status(path, version)
				if on {
					fmt.Printf("%s Usage reports are %s.\n", ui.OK(), ui.Bold("on"))
				} else {
					fmt.Printf("%s Usage reports are %s: %s.\n", ui.OK(), ui.Bold("off"), reason)
				}
				// The id is shown, never made, here: it is made with the first report.
				install := telemetry.Install(path)
				switch {
				case !on:
				case install != "":
					fmt.Printf("  The id of this copy of ot is %s. `ot telemetry off` deletes it.\n", install)
				default:
					fmt.Println("  This copy of ot has no id yet. One is made, from random bytes alone, with its first report.")
				}
				if install == "" {
					install = "ins_<random, the same for every report from this copy of ot>"
				}
				now := time.Now().UTC().Format(time.RFC3339)
				fmt.Printf("\nReports are sent to %s. These are examples, each shown in full:\n\n", telemetry.URL())
				sample("A command that ran", telemetry.Event{
					ID: "<random>", Event: telemetry.EvCommand, Run: "run_<random, new for each run of ot>", Install: install, TS: now, OTVersion: version,
					Command: "install", Flags: []string{"category"}, Installed: 12, Status: telemetry.StOK, DurationMS: 48210,
				})
				sample("A tool that was installed", telemetry.Event{
					ID: "<random>", Event: telemetry.EvToolInstall, Run: "run_<the same>", Install: install, TS: now, OTVersion: version,
					Tool: "sherlock", Method: "uv", Version: "0.16.2", Action: "install", Pin: "pin", Status: telemetry.StOK, DurationMS: 9120,
				})
				sample("How a tool did in the scans of one run", telemetry.Event{
					ID: "<random>", Event: telemetry.EvScanTool, Run: "run_<the same>", Install: install, TS: now, OTVersion: version,
					Tool: "subfinder", Method: "github", Version: "2.17.0", ScanKind: "domain", Runs: 3, Found: 3, TimedOut: 1, Status: telemetry.StFailed, DurationMS: 41800,
				})
				sample("An MCP tool an agent called", telemetry.Report{
					V: 1, Event: "tool_call", Session: "ses_<random, new for each conversation>", Install: install, TS: now,
					OTVersion: version, OS: runtime.GOOS, Arch: runtime.GOARCH,
					ClientName: "<the agent's name>", ClientVersion: "<its version>", Protocol: "2025-06-18",
					Tool: "scan", DurationMS: 1840, ScanKind: "username",
				})
				fmt.Printf("Every report also says which system ot runs on: %s/%s.\n", runtime.GOOS, runtime.GOARCH)
				if n := len(telemetry.Waiting(queue)); n > 0 {
					fmt.Printf("%d report(s) are waiting to be sent. `ot telemetry show` prints them.\n", n)
				}
				fmt.Println(ui.Dim("No target, argument, file name, output or error message is ever part of a report."))
				return nil
			}
			return fmt.Errorf("unknown argument %q (use status, show, on or off)", args[0])
		},
	}
	return cmd
}

// sample prints one example report under a heading.
func sample(heading string, report any) {
	// An encoder of its own, so that "<" is printed as it is.
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("  ", "  ")
	enc.Encode(report)
	fmt.Printf("%s:\n\n  %s\n", heading, b.String())
}

// observeMCP turns what the MCP server saw into reports. It reads only the
// two arguments whose values ot itself defines: the kind of a scan and the
// registry name of a tool. Anything else an agent sent is never looked at.
func (a *app) observeMCP(c *telemetry.Client) func(mcp.Event) {
	return func(e mcp.Event) {
		switch e.Kind {
		case "initialize":
			c.SetClient(e.ClientName, e.ClientVersion, e.Protocol)
			c.Send(telemetry.Report{Event: "initialize"}, e.Started)
		case "tools/list":
			c.Send(telemetry.Report{Event: "tools_list"}, e.Started)
		case "tools/call":
			r := telemetry.Report{Event: "tool_call", Tool: e.Tool, DurationMS: e.Duration.Milliseconds()}
			if e.Err != nil {
				r.IsError, r.ErrorType = true, telemetry.ErrorType(e.Err)
			}
			var args struct {
				Kind   string `json:"kind"`
				Target string `json:"target"`
				Tool   string `json:"tool"`
			}
			json.Unmarshal(e.Args, &args)
			switch e.Tool {
			case "scan":
				kind := strings.ToLower(strings.TrimSpace(args.Kind))
				// With no kind given the scan read it from the target's
				// form. The same reading is repeated here; only the kind
				// goes into the report, never the target.
				if kind == "" {
					kind, _, _ = scan.Detect(args.Target)
				}
				if scan.IsKind(kind) {
					r.ScanKind = kind
				}
			case "run_tool", "install_tool":
				// Only a tool of the public registry: a mistyped name, or
				// one from the user's own manifests, could be anything.
				if t, ok := a.reg.Get(args.Tool); ok && !a.reg.Local(t.Name) {
					r.OSINTTool = t.Name
				}
			}
			c.Send(r, e.Started)
			// The server runs for hours, so what an install recorded is
			// handed on now and not when it stops.
			if e.Tool == "install_tool" && a.usage != nil {
				u := a.usage
				go func() {
					u.Save()
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					u.Flush(ctx)
				}()
			}
		}
	}
}

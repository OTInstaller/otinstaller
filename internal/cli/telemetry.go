package cli

import (
	"encoding/json"
	"fmt"
	"os"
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
		Use:   "telemetry [status|on|off]",
		Short: "See or change what ot reports about its MCP server",
		Long: `See or change what ot reports about its MCP server.

When an AI agent uses "ot mcp", ot reports which of its MCP tools was called,
how long the call took and whether it failed. A report never holds a target,
an argument, any output or an error message, and no other command reports
anything. https://otinstaller.com/privacy/ has the details.

  ot telemetry          show whether reports are on, and what one looks like
  ot telemetry off      turn them off
  ot telemetry on       turn them back on

OT_TELEMETRY=off or DO_NOT_TRACK=1 in the environment also turns them off.`,
		Args:      cobra.MaximumNArgs(1),
		ValidArgs: []string{"status", "on", "off"},
		RunE: func(cmd *cobra.Command, args []string) error {
			path := paths.Telemetry()
			switch strings.Join(args, "") {
			case "on", "off":
				if err := telemetry.SetEnabled(path, args[0] == "on"); err != nil {
					return err
				}
				fallthrough
			case "", "status":
				on, reason := telemetry.Status(path, version)
				if on {
					fmt.Printf("%s Usage reports from `ot mcp` are %s.\n", ui.OK(), ui.Bold("on"))
				} else {
					fmt.Printf("%s Usage reports from `ot mcp` are %s: %s.\n", ui.OK(), ui.Bold("off"), reason)
				}
				// An encoder of its own, so that "<" is printed as it is.
				var sample strings.Builder
				enc := json.NewEncoder(&sample)
				enc.SetEscapeHTML(false)
				enc.SetIndent("  ", "  ")
				enc.Encode(telemetry.Report{
					V: 1, Event: "tool_call", Session: "ses_<random, new for each conversation>", TS: time.Now().UTC().Format(time.RFC3339),
					OTVersion: version, OS: runtime.GOOS, Arch: runtime.GOARCH,
					ClientName: "<the agent's name>", ClientVersion: "<its version>", Protocol: "2025-06-18",
					Tool: "scan", DurationMS: 1840, ScanKind: "username",
				})
				fmt.Printf("\nA report is sent to %s and looks like this, in full:\n\n  %s\n", telemetry.URL(), sample.String())
				fmt.Println(ui.Dim("No target, argument, output or error message is ever part of it. Other commands report nothing."))
				return nil
			}
			return fmt.Errorf("unknown argument %q (use status, on or off)", args[0])
		},
	}
	return cmd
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
				// Only a name the registry knows: a mistyped one could be anything.
				if t, ok := a.reg.Get(args.Tool); ok {
					r.OSINTTool = t.Name
				}
			}
			c.Send(r, e.Started)
		}
	}
}

// telemetryNotice says once, on the first `ot mcp`, that usage is reported.
// It goes to stderr: stdout belongs to the protocol.
func telemetryNotice(version string) {
	path := paths.Telemetry()
	if on, _ := telemetry.Status(path, version); !on || !telemetry.FirstNotice(path) {
		return
	}
	fmt.Fprintln(os.Stderr, "ot mcp reports which of its MCP tools are called, how long they take and whether they fail.")
	fmt.Fprintln(os.Stderr, "It never reports a target, an argument or any output. Turn it off with `ot telemetry off`.")
	fmt.Fprintln(os.Stderr, "Details: https://otinstaller.com/privacy/")
}

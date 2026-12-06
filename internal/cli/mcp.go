package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/mcp"
	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/scan"
	"github.com/otinstaller/otinstaller/internal/telemetry"
)

// mcpOutputLimit caps how much of a tool's output goes back to the model.
const mcpOutputLimit = 60_000

func (a *app) mcpCmd(version string) *cobra.Command {
	var allowActive, allowInstall bool
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve ot's tools to an AI agent over the Model Context Protocol",
		Long: `Serve ot's tools to an AI agent over the Model Context Protocol (stdio).

The agent can list tools, run a merged scan of a username, email address,
domain, phone number, IP address or URL, and run any installed tool with
its own arguments.

Two things are off unless you turn them on:
  --allow-active    let the agent run tools that send traffic to the target
                    (port scanners, crawlers, brute-forcers)
  --allow-install   let the agent install tools from ot's registry

` + proxyHelp + `
The agent is told which tools were left out for that reason.

Register it with an MCP client as the command "ot mcp". For Claude Code:
  claude mcp add ot -- ot mcp

ot reports which of these tools are called, how long they take and whether
they fail, never a target, an argument or any output, and nothing at all
when a proxy is set. "ot telemetry off" turns that off; "ot telemetry"
shows exactly what is sent.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.useProxy(cmd); err != nil {
				return err
			}
			a.proxyNotice()
			srv := &mcp.Server{
				Name:    "ot",
				Version: version,
				Instructions: "ot runs open-source OSINT tools. Use `scan` for a merged answer about a username, email address, " +
					"domain, phone number, IP address or URL. Use `list_tools` to see what is installed, and `run_tool` to run one tool " +
					"with its own command-line arguments. A case is a named set of scans kept on the user's machine: `save_to_case` adds " +
					"a scan to one, `list_cases` and `get_case` read them back, and `case_changes` shows what changed between two scans " +
					"of the same target. Only investigate targets the user asked about.",
				Tools: a.mcpTools(allowActive, allowInstall),
			}
			// A newer registry, for the next time the server starts.
			if registryRefreshWanted() {
				go a.startRegistryRefresh(newIndexFetcher().fetch, updateCheckLimit+time.Second)()
			}
			// Which tools agents call, how long they take and whether they fail; see `ot telemetry`.
			// a.usage is nil when this run reports nothing: reports are off,
			// a proxy was asked for, or this run showed the notice.
			var reports *telemetry.Client
			if a.usage != nil && a.proxy == nil {
				reports = telemetry.New(paths.Telemetry(), version)
			}
			defer reports.Close()
			if reports != nil {
				srv.Observe = a.observeMCP(reports)
			}
			return srv.Serve(cmd.Context(), os.Stdin, os.Stdout)
		},
	}
	cmd.Flags().BoolVar(&allowActive, "allow-active", false, "let the agent run tools that send traffic to the target")
	cmd.Flags().BoolVar(&allowInstall, "allow-install", false, "let the agent install tools from the registry")
	proxyFlags(cmd)
	return cmd
}

func object(required []string, props map[string]any) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func prop(typ, desc string) map[string]any {
	return map[string]any{"type": typ, "description": desc}
}

func toJSON(v any) (string, error) {
	data, err := json.MarshalIndent(v, "", " ")
	return string(data), err
}

func (a *app) mcpTools(allowActive, allowInstall bool) []mcp.Tool {
	// Installing changes the shared install state; one at a time.
	var installMu sync.Mutex

	// The scans of this session, so that one can be saved to a case later.
	scans := &scanMemory{reports: map[string]*scan.Report{}}

	tools := []mcp.Tool{
		{
			Name:        "list_tools",
			Title:       "List OSINT tools",
			Description: "List the OSINT tools ot knows, with what each does, the target kinds it accepts and whether it is installed.",
			ReadOnly:    true, Local: true, Structured: true,
			InputSchema: object(nil, map[string]any{
				"query":          prop("string", "Only tools matching these words (name, category, target kind or description)."),
				"installed_only": prop("boolean", "Only tools that are installed."),
			}),
			Handler: func(_ context.Context, raw json.RawMessage) (string, error) {
				var in struct {
					Query         string `json:"query"`
					InstalledOnly bool   `json:"installed_only"`
				}
				if err := json.Unmarshal(raw, &in); err != nil {
					return "", err
				}
				list := a.reg.All()
				if strings.TrimSpace(in.Query) != "" {
					list = a.reg.Search(in.Query)
				}
				type row struct {
					Name        string   `json:"name"`
					Description string   `json:"description"`
					Categories  []string `json:"categories"`
					Inputs      []string `json:"inputs,omitempty"`
					Installed   bool     `json:"installed"`
					ActiveScan  bool     `json:"active_scan,omitempty"`
					Notes       string   `json:"notes,omitempty"`
					// NoProxy is why the tool will not be started while
					// this server sends tools through a proxy.
					NoProxy string `json:"not_through_proxy,omitempty"`
				}
				rows := []row{}
				for _, t := range list {
					installed := a.st.Get(t.Name) != nil
					if in.InstalledOnly && !installed {
						continue
					}
					rows = append(rows, row{t.Name, t.Description, t.Categories, t.Inputs, installed, t.ActiveScan, t.Notes, a.proxyBlock(t.Name)})
				}
				return toJSON(map[string]any{"tools": rows})
			},
		},
		{
			Name:        "scan",
			Title:       "Scan a target",
			Description: a.mcpScanDescription(allowActive),
			// A scan changes nothing here: its report is kept only if
			// save_to_case is called with its scan_id.
			ReadOnly: true, Structured: true,
			InputSchema: object([]string{"target"}, map[string]any{
				"target":          prop("string", "The username, email address, domain name, phone number (with country code, such as +14155550100), IP address or URL."),
				"kind":            map[string]any{"type": "string", "enum": scan.Kinds, "description": "What the target is. Leave it out to have it read from the target's form; give it when that is ambiguous, as for the username john.doe, which reads as a domain."},
				"tools":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Tools to use instead of the defaults for this kind."},
				"timeout_seconds": prop("integer", "How long each tool may run. Default 300."),
				"limit":           prop("integer", "Most findings to return per finding type. Default 100; the totals are always reported."),
			}),
			Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var in struct {
					Kind    string   `json:"kind"`
					Target  string   `json:"target"`
					Tools   []string `json:"tools"`
					Timeout int      `json:"timeout_seconds"`
					Limit   int      `json:"limit"`
				}
				if err := json.Unmarshal(raw, &in); err != nil {
					return "", err
				}
				kind := strings.ToLower(strings.TrimSpace(in.Kind))
				if kind == "" {
					var err error
					if kind, _, err = scan.Detect(in.Target); err != nil {
						return "", err
					}
				}
				target, err := scan.Normalize(kind, in.Target)
				if err != nil {
					return "", err
				}
				adapters, err := scan.For(kind, in.Tools)
				if err != nil {
					return "", err
				}
				ready, missing, unusable := a.usable(adapters)
				// Tools that connect to the target wait for the user's say-so.
				var held []string
				if !allowActive {
					held = a.activeTools(ready)
					kept := ready[:0:0]
					for _, ad := range ready {
						if !hasFold(held, ad.Tool) {
							kept = append(kept, ad)
						}
					}
					ready = kept
				}
				if len(ready) == 0 {
					var why []string
					if len(held) > 0 {
						why = append(why, fmt.Sprintf("%s %s traffic to the target, and this server was started without --allow-active: "+
							"ask the user to confirm they are authorised to scan the target and to restart `ot mcp` with that flag",
							strings.Join(held, ", "), plural(len(held), "sends", "send")))
					}
					if len(missing) > 0 {
						why = append(why, fmt.Sprintf("%s %s not installed: the user can install with `ot install %s`",
							strings.Join(missing, ", "), plural(len(missing), "is", "are"), strings.Join(missing, " ")))
					}
					for tool, reason := range unusable {
						why = append(why, tool+": "+reason)
					}
					return "", fmt.Errorf("no tool can scan %s here. %s", scan.Noun(kind), strings.Join(why, ". "))
				}
				runner, err := a.scanRunner(ready)
				if err != nil {
					return "", err
				}
				timeout := 5 * time.Minute
				if in.Timeout > 0 {
					timeout = time.Duration(min(in.Timeout, 1800)) * time.Second
				}
				// A client that asked for progress hears of each tool as it finishes.
				finished := 0
				rep := scan.Run(ctx, kind, target, ready, runner, timeout, func(r scan.ToolResult) {
					finished++
					mcp.Progress(ctx, finished, len(ready), fmt.Sprintf("%s: %s, %d found", r.Tool, r.Status, r.Findings))
				})
				rep.Proxied = a.proxy != nil

				limit := 100
				if in.Limit > 0 {
					limit = in.Limit
				}
				totals, kept := map[string]int{}, map[string]int{}
				shown := []scan.Finding{}
				for _, f := range rep.Findings {
					totals[f.Type]++
					if kept[f.Type] < limit {
						kept[f.Type]++
						shown = append(shown, f)
					}
				}
				out := map[string]any{
					"scan_id": scans.keep(rep),
					"kind":    rep.Kind, "target": rep.Target, "tools": rep.Tools,
					"totals_by_type": totals, "findings": shown,
				}
				if len(shown) < len(rep.Findings) {
					out["truncated"] = fmt.Sprintf("showing %d of %d findings; raise `limit` for more", len(shown), len(rep.Findings))
				}
				if len(missing) > 0 {
					out["not_installed"] = missing
				}
				if len(held) > 0 {
					out["needs_allow_active"] = held
				}
				if len(unusable) > 0 {
					out["not_usable"] = unusable
				}
				if a.proxy != nil {
					out["proxy"] = a.proxy.String()
				}
				return toJSON(out)
			},
		},
		{
			Name:  "run_tool",
			Title: "Run one tool",
			Description: "Run one installed tool with its own command-line arguments and return its output and exit code. " +
				"Use the tool's --help (or -h) first if unsure of its arguments. No shell is involved: pass each argument as a separate array item.",
			// A tool's own options can write and overwrite files, so
			// nothing reassuring is said about this one.
			Structured: true,
			InputSchema: object([]string{"tool"}, map[string]any{
				"tool":            prop("string", "Tool name, as shown by list_tools."),
				"args":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Arguments for the tool."},
				"timeout_seconds": prop("integer", "How long the tool may run. Default 120, at most 900."),
			}),
			Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var in struct {
					Tool    string   `json:"tool"`
					Args    []string `json:"args"`
					Timeout int      `json:"timeout_seconds"`
				}
				if err := json.Unmarshal(raw, &in); err != nil {
					return "", err
				}
				t, err := a.tool(in.Tool)
				if err != nil {
					return "", err
				}
				if a.st.Get(t.Name) == nil {
					return "", fmt.Errorf("%s is not installed; the user can install it with `ot install %s`", t.Name, t.Name)
				}
				if t.ActiveScan && !allowActive {
					return "", fmt.Errorf("%s sends traffic to its target, and this server was started without --allow-active. "+
						"Ask the user to confirm they are authorised to scan the target and to restart `ot mcp` with that flag", t.Name)
				}
				if why := a.proxyBlock(t.Name); why != "" {
					return "", fmt.Errorf("%s was not started. The user started this server with a proxy, and %s would not go through it: %s. "+
						"Do not look for another way to run it; tell the user, who can restart `ot mcp` without the proxy", t.Name, t.Name, why)
				}
				runner, err := a.scanRunner([]*scan.Adapter{{Tool: t.Name}})
				if err != nil {
					return "", err
				}
				timeout := 120
				if in.Timeout > 0 {
					timeout = min(in.Timeout, 900)
				}
				rctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
				defer cancel()
				stdout, stderr, runErr := runner(rctx, t.Name, in.Args, "", nil)

				out := map[string]any{"exit_code": 0}
				var xe *exec.ExitError
				switch {
				case errors.Is(rctx.Err(), context.DeadlineExceeded):
					out["exit_code"] = -1
					out["timed_out"] = fmt.Sprintf("stopped after %ds", timeout)
				case errors.As(runErr, &xe):
					out["exit_code"] = xe.ExitCode()
				case runErr != nil:
					return "", fmt.Errorf("starting %s: %w", t.Name, runErr)
				}
				out["stdout"] = clip(string(stdout))
				if len(stderr) > 0 {
					out["stderr"] = clip(string(stderr))
				}
				return toJSON(out)
			},
		},
	}
	tools = append(tools, a.mcpCaseTools(scans)...)

	if allowInstall {
		tools = append(tools, mcp.Tool{
			Name:        "install_tool",
			Title:       "Install a tool",
			Description: "Install a tool from ot's registry at its pinned, checksum-verified version.",
			Additive:    true,
			InputSchema: object([]string{"tool"}, map[string]any{"tool": prop("string", "Tool name, as shown by list_tools.")}),
			Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var in struct {
					Tool string `json:"tool"`
				}
				if err := json.Unmarshal(raw, &in); err != nil {
					return "", err
				}
				installMu.Lock()
				defer installMu.Unlock()
				inst, err := a.install(ctx, in.Tool, installOpts{})
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("%s %s is installed (via %s)", inst.Name, inst.Version, inst.Method), nil
			},
		})
	}
	// The server stays up for a whole conversation, while its user may
	// install or remove a tool from a terminal. Each call starts from the
	// record of installed tools as it is now.
	for i := range tools {
		handle := tools[i].Handler
		tools[i].Handler = func(ctx context.Context, raw json.RawMessage) (string, error) {
			if err := a.st.Refresh(); err != nil {
				return "", err
			}
			return handle(ctx, raw)
		}
	}
	return tools
}

// mcpScanDescription tells the model which tools scan each kind of target,
// and which of them it may not use on this server.
func (a *app) mcpScanDescription(allowActive bool) string {
	var kinds []string
	for _, kind := range scan.Kinds {
		defaults, optional := scan.Tools(kind)
		line := kind + " (" + strings.Join(defaults, ", ")
		if len(optional) > 0 {
			line += "; on request " + strings.Join(optional, ", ")
		}
		kinds = append(kinds, line+")")
	}
	active := a.activeTools(scan.Adapters)
	rule := "They connect to the target, which the user has allowed on this server."
	if !allowActive {
		rule = "They connect to the target and are left out here, because this server was started without --allow-active; " +
			"a scan says so under needs_allow_active."
	}
	return "Run several installed tools against one target at once and return the merged findings. " +
		"Kinds and their tools: " + strings.Join(kinds, ", ") + ". " +
		"Most of these look the target up in public sources. The exceptions are " + strings.Join(active, ", ") + ". " + rule +
		" A scan can take a few minutes."
}

// clip shortens long output, keeping the start and the end.
func clip(s string) string {
	s = stripANSI(s)
	if len(s) <= mcpOutputLimit {
		return s
	}
	half := mcpOutputLimit / 2
	return s[:half] + fmt.Sprintf("\n\n[... %d characters omitted ...]\n\n", len(s)-mcpOutputLimit) + s[len(s)-half:]
}

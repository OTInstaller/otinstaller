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

The agent can list tools, run a merged scan of a username, email, domain or
phone number, and run any installed tool with its own arguments.

Two things are off unless you turn them on:
  --allow-active    let the agent run tools that send traffic to the target
                    (port scanners, crawlers, brute-forcers)
  --allow-install   let the agent install tools from ot's registry

Register it with an MCP client as the command "ot mcp". For Claude Code:
  claude mcp add ot -- ot mcp

ot reports which of these tools are called, how long they take and whether
they fail, never a target, an argument or any output. "ot telemetry off"
turns that off; "ot telemetry" shows exactly what is sent.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			srv := &mcp.Server{
				Name:    "ot",
				Version: version,
				Instructions: "ot runs open-source OSINT tools. Use `scan` for a merged answer about a username, email, " +
					"domain or phone number. Use `list_tools` to see what is installed, and `run_tool` to run one tool " +
					"with its own command-line arguments. Only investigate targets the user asked about.",
				Tools: a.mcpTools(allowActive, allowInstall),
			}
			// A newer registry, for the next time the server starts.
			if registryRefreshWanted() {
				go a.startRegistryRefresh(newIndexFetcher().fetch, updateCheckLimit+time.Second)()
			}
			// Which tools agents call, how long they take and whether they fail; see `ot telemetry`.
			telemetryNotice(version)
			reports := telemetry.New(paths.Telemetry(), version)
			defer reports.Close()
			if reports != nil {
				srv.Observe = a.observeMCP(reports)
			}
			return srv.Serve(cmd.Context(), os.Stdin, os.Stdout)
		},
	}
	cmd.Flags().BoolVar(&allowActive, "allow-active", false, "let the agent run tools that send traffic to the target")
	cmd.Flags().BoolVar(&allowInstall, "allow-install", false, "let the agent install tools from the registry")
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

	tools := []mcp.Tool{
		{
			Name:        "list_tools",
			Description: "List the OSINT tools ot knows, with what each does, the target kinds it accepts and whether it is installed.",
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
				}
				rows := []row{}
				for _, t := range list {
					installed := a.st.Get(t.Name) != nil
					if in.InstalledOnly && !installed {
						continue
					}
					rows = append(rows, row{t.Name, t.Description, t.Categories, t.Inputs, installed, t.ActiveScan, t.Notes})
				}
				return toJSON(rows)
			},
		},
		{
			Name: "scan",
			Description: "Run several installed tools against one target at once and return the merged findings. " +
				"Kinds: username (sherlock, maigret, socialscan), email (holehe, socialscan), domain (subfinder, theharvester; dnstwist on request), phone (phoneinfoga). " +
				"All of these are passive lookups. A scan can take a few minutes.",
			InputSchema: object([]string{"kind", "target"}, map[string]any{
				"kind":            map[string]any{"type": "string", "enum": scan.Kinds, "description": "What the target is."},
				"target":          prop("string", "The username, email address, domain name or phone number (with country code, such as +14155550100)."),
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
				kind := strings.ToLower(in.Kind)
				target, err := scan.Normalize(kind, in.Target)
				if err != nil {
					return "", err
				}
				adapters, err := scan.For(kind, in.Tools)
				if err != nil {
					return "", err
				}
				var ready []*scan.Adapter
				var missing []string
				for _, ad := range adapters {
					if a.st.Get(ad.Tool) == nil {
						missing = append(missing, ad.Tool)
						continue
					}
					ready = append(ready, ad)
				}
				if len(ready) == 0 {
					return "", fmt.Errorf("none of the tools for a %s scan are installed (%s); install them with `ot install %s`",
						kind, strings.Join(missing, ", "), strings.Join(missing, " "))
				}
				runner, err := a.scanRunner(ready)
				if err != nil {
					return "", err
				}
				timeout := 5 * time.Minute
				if in.Timeout > 0 {
					timeout = time.Duration(min(in.Timeout, 1800)) * time.Second
				}
				rep := scan.Run(ctx, kind, target, ready, runner, timeout, nil)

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
					"kind": rep.Kind, "target": rep.Target, "tools": rep.Tools,
					"totals_by_type": totals, "findings": shown,
				}
				if len(shown) < len(rep.Findings) {
					out["truncated"] = fmt.Sprintf("showing %d of %d findings; raise `limit` for more", len(shown), len(rep.Findings))
				}
				if len(missing) > 0 {
					out["not_installed"] = missing
				}
				return toJSON(out)
			},
		},
		{
			Name: "run_tool",
			Description: "Run one installed tool with its own command-line arguments and return its output and exit code. " +
				"Use the tool's --help (or -h) first if unsure of its arguments. No shell is involved: pass each argument as a separate array item.",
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
				stdout, stderr, runErr := runner(rctx, t.Name, in.Args, "")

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

	if allowInstall {
		tools = append(tools, mcp.Tool{
			Name:        "install_tool",
			Description: "Install a tool from ot's registry at its pinned, checksum-verified version.",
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

// clip shortens long output, keeping the start and the end.
func clip(s string) string {
	s = stripANSI(s)
	if len(s) <= mcpOutputLimit {
		return s
	}
	half := mcpOutputLimit / 2
	return s[:half] + fmt.Sprintf("\n\n[... %d characters omitted ...]\n\n", len(s)-mcpOutputLimit) + s[len(s)-half:]
}

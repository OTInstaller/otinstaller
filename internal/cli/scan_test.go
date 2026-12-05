package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otinstaller/otinstaller/internal/mcp"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/scan"
	"github.com/otinstaller/otinstaller/internal/state"
)

func TestScanTargets(t *testing.T) {
	show := func(ts []scanTarget) string {
		var out []string
		for _, t := range ts {
			out = append(out, t.kind+"="+t.target)
		}
		return strings.Join(out, " ")
	}
	cases := []struct {
		args, lines []string
		want        string
	}{
		// A kind named first applies to every target.
		{[]string{"username", "john.doe", "@jane"}, nil, "username=john.doe username=jane"},
		{[]string{"Domain", "Example.COM"}, nil, "domain=example.com"},
		// Without one, each target's kind is read from its form.
		{[]string{"johndoe", "jane@example.com", "example.com", "192.0.2.1", "example.com/login", "+1 415 555 0100"}, nil,
			"username=johndoe email=jane@example.com domain=example.com ip=192.0.2.1 url=https://example.com/login phone=+14155550100"},
		// Targets from a file follow the ones on the command line; a repeat is scanned once.
		{[]string{"example.com"}, []string{"example.org", "EXAMPLE.com"}, "domain=example.com domain=example.org"},
		{[]string{"ip"}, []string{"192.0.2.1", "2001:db8::1"}, "ip=192.0.2.1 ip=2001:db8::1"},
	}
	for _, c := range cases {
		got, err := scanTargets(c.args, c.lines)
		if err != nil || show(got) != c.want {
			t.Errorf("scanTargets(%v, %v) = %s, %v\n   want %s", c.args, c.lines, show(got), err, c.want)
		}
	}

	got, err := scanTargets([]string{"john.doe"}, nil)
	if err != nil || len(got) != 1 || got[0].kind != scan.Domain || got[0].also != scan.Username {
		t.Errorf("john.doe = %+v, %v; want a domain that could also be a username", got, err)
	}

	for _, args := range [][]string{
		nil,                          // nothing to scan
		{"email"},                    // a kind and no target
		{"email", "not-an-email"},    // the named kind does not fit
		{"example.com", "two words"}, // one bad target stops the run before it starts
	} {
		if got, err := scanTargets(args, nil); err == nil {
			t.Errorf("scanTargets(%v) = %+v; want an error", args, got)
		}
	}
}

func TestReadTargets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "targets.txt")
	if err := os.WriteFile(path, []byte("\uFEFF# people\r\njohndoe\r\n\r\n  jane@example.com  \n#example.org\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readTargets(path, nil)
	if err != nil || strings.Join(got, "|") != "johndoe|jane@example.com" {
		t.Errorf("readTargets = %q, %v; want the two targets, without the comments and the byte-order mark", got, err)
	}
	got, err = readTargets("-", strings.NewReader("example.com\n"))
	if err != nil || len(got) != 1 || got[0] != "example.com" {
		t.Errorf("standard input = %q, %v", got, err)
	}
	if _, err := readTargets("-", strings.NewReader("# nothing here\n\n")); err == nil {
		t.Error("a file with no targets should be an error, not a scan of nothing")
	}
}

// scanTool returns the handler of the MCP server's scan tool.
func scanTool(t *testing.T, a *app, allowActive bool) func(args string) (map[string]any, error) {
	t.Helper()
	var tool *mcp.Tool
	tools := a.mcpTools(allowActive, false)
	for i := range tools {
		if tools[i].Name == "scan" {
			tool = &tools[i]
		}
	}
	if tool == nil {
		t.Fatal("the MCP server offers no scan tool")
	}
	return func(args string) (map[string]any, error) {
		text, err := tool.Handler(context.Background(), json.RawMessage(args))
		if err != nil {
			return nil, err
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("scan returned %q, which is not JSON: %v", text, err)
		}
		return out, nil
	}
}

// installed records a tool as installed without installing anything. Its
// program does not exist, so a scan that reaches it reports a failed run.
func installed(t *testing.T, a *app, name, method string) {
	t.Helper()
	inst := &state.Installed{Name: name, Version: "1.0.0", Method: method, Bin: filepath.Join(t.TempDir(), name)}
	if method == registry.Docker {
		inst.Bin, inst.Image = "", "example/"+name+":1.0.0"
	}
	if err := a.st.Put(inst); err != nil {
		t.Fatal(err)
	}
}

// sherlock hands its results over as a file, which a Docker install keeps
// inside the container. A scan must say that, not that the file is missing.
func TestScanLeavesOutDockerInstallsThatNeedFiles(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	installed(t, a, "sherlock", registry.Docker)

	adapters, err := scan.For(scan.Username, []string{"sherlock"})
	if err != nil {
		t.Fatal(err)
	}
	ready, missing, unusable := a.usable(adapters)
	if len(ready) != 0 || len(missing) != 0 || !strings.Contains(unusable["sherlock"], "Docker") {
		t.Errorf("usable = %v, %v, %v; want sherlock set aside for its Docker install", ready, missing, unusable)
	}
	_, err = scanTool(t, a, false)(`{"target":"johndoe","tools":["sherlock"]}`)
	if err == nil || !strings.Contains(err.Error(), "Docker") {
		t.Errorf("MCP scan error = %v; want it to name the Docker install", err)
	}
}

// Tools that connect to the target stay out of an agent's scans until the
// server is started with --allow-active.
func TestMCPScanHoldsBackActiveTools(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	for _, name := range []string{"httpx", "tlsx", "cdncheck"} {
		installed(t, a, name, registry.GitHub)
	}
	scanOff := scanTool(t, a, false)

	// Every default tool for a URL is active, so nothing can run.
	_, err := scanOff(`{"target":"https://example.com/"}`)
	if err == nil || !strings.Contains(err.Error(), "--allow-active") || !strings.Contains(err.Error(), "httpx") {
		t.Errorf("url scan error = %v; want it to ask for --allow-active and name the tools", err)
	}

	// A passive tool still runs, and the report says what was left out.
	out, err := scanOff(`{"target":"192.0.2.1","tools":["cdncheck","httpx"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if out["kind"] != scan.IPAddress {
		t.Errorf("kind = %v; want it read from the target", out["kind"])
	}
	if held, _ := out["needs_allow_active"].([]any); len(held) != 1 || held[0] != "httpx" {
		t.Errorf("needs_allow_active = %v; want httpx", out["needs_allow_active"])
	}
	if ran, _ := out["tools"].([]any); len(ran) != 1 || ran[0].(map[string]any)["tool"] != "cdncheck" {
		t.Errorf("tools that ran = %v; want cdncheck alone", out["tools"])
	}

	// With the flag, the same scan uses both.
	out, err = scanTool(t, a, true)(`{"kind":"ip","target":"192.0.2.1","tools":["cdncheck","httpx"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if ran, _ := out["tools"].([]any); len(ran) != 2 {
		t.Errorf("tools that ran with --allow-active = %v; want cdncheck and httpx", out["tools"])
	}
	if _, ok := out["needs_allow_active"]; ok {
		t.Error("nothing should be held back with --allow-active")
	}

	if d := a.mcpScanDescription(false); !strings.Contains(d, "--allow-active") || !strings.Contains(d, "wafw00f") || !strings.Contains(d, "ip (") {
		t.Errorf("scan description = %q; want the kinds, the active tools and the flag", d)
	}
}

// The notice about sending traffic is shown once per tool, as for `ot run`.
func TestScanWarnsOnceAboutActiveTools(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	adapters, err := scan.For(scan.URL, []string{"httpx", "wafw00f"})
	if err != nil {
		t.Fatal(err)
	}
	passive, _ := scan.For(scan.Domain, []string{"subfinder"})
	if got := a.activeTools(append(adapters, passive...)); strings.Join(got, ",") != "httpx,wafw00f" {
		t.Errorf("active tools = %v", got)
	}
	if err := a.warnActive(adapters); err != nil {
		t.Fatal(err)
	}
	if !a.st.Acked("httpx") || !a.st.Acked("wafw00f") || a.st.Acked("subfinder") {
		t.Error("the notice should be recorded for httpx and wafw00f only")
	}
}

func TestScanHelpListsEveryKind(t *testing.T) {
	help := scanKindsHelp()
	for _, kind := range scan.Kinds {
		if !strings.Contains(help, "  "+kind+" ") {
			t.Errorf("the help has no line for %s:\n%s", kind, help)
		}
	}
	if !strings.Contains(help, "(wafw00f with --tools)") {
		t.Errorf("opt-in tools should be marked:\n%s", help)
	}
}

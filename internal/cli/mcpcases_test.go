package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/otinstaller/otinstaller/internal/cases"
	"github.com/otinstaller/otinstaller/internal/mcp"
	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/scan"
)

// caller returns a function that calls one of the server's tools and
// decodes the object it returns.
func caller(t *testing.T, tools []mcp.Tool) func(name, args string) (map[string]any, error) {
	t.Helper()
	return func(name, args string) (map[string]any, error) {
		for _, tool := range tools {
			if tool.Name != name {
				continue
			}
			text, err := tool.Handler(context.Background(), json.RawMessage(args))
			if err != nil {
				return nil, err
			}
			var out map[string]any
			if err := json.Unmarshal([]byte(text), &out); err != nil {
				t.Fatalf("%s returned %q, which is not a JSON object: %v", name, text, err)
			}
			return out, nil
		}
		t.Fatalf("the server offers no tool named %s", name)
		return nil, nil
	}
}

func TestMCPKeepsScansInCases(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	installed(t, a, "cdncheck", registry.GitHub)
	call := caller(t, a.mcpTools(false, false))

	if out, err := call("list_cases", `{}`); err != nil || len(out["cases"].([]any)) != 0 {
		t.Fatalf("list_cases with no cases = %v, %v; want an empty list", out, err)
	}

	scanned, err := call("scan", `{"target":"192.0.2.1"}`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := scanned["scan_id"].(string)
	if id == "" {
		t.Fatalf("the scan has no scan_id: %v", scanned)
	}

	saved, err := call("save_to_case", `{"scan_id":"`+id+`","case":"acme"}`)
	if err != nil {
		t.Fatal(err)
	}
	if saved["target"] != "192.0.2.1" || saved["scans_in_case"] != float64(1) || saved["note"] != nil {
		t.Errorf("save_to_case = %v", saved)
	}
	// An agent that repeats itself must not fill the case with copies.
	again, err := call("save_to_case", `{"scan_id":"`+id+`","case":"acme"}`)
	if err != nil || again["note"] == nil || again["scans_in_case"] != float64(1) {
		t.Errorf("saving the same scan twice = %v, %v; want a note and still one scan", again, err)
	}
	// The same scan may go into another case.
	if other, err := call("save_to_case", `{"scan_id":"`+id+`","case":"other"}`); err != nil || other["note"] != nil {
		t.Errorf("saving to a second case = %v, %v", other, err)
	}

	for _, bad := range []string{
		`{"scan_id":"scan-99","case":"acme"}`,
		`{"scan_id":"` + id + `","case":"../outside"}`,
		`{"scan_id":"` + id + `","case":""}`,
	} {
		if out, err := call("save_to_case", bad); err == nil {
			t.Errorf("save_to_case %s = %v; want an error", bad, out)
		}
	}

	listed, err := call("list_cases", `{}`)
	if err != nil || len(listed["cases"].([]any)) != 2 {
		t.Errorf("list_cases = %v, %v; want acme and other", listed, err)
	}

	got, err := call("get_case", `{"case":"acme"}`)
	if err != nil {
		t.Fatal(err)
	}
	rows := got["scans"].([]any)
	if len(rows) != 1 {
		t.Fatalf("get_case = %v", got)
	}
	row := rows[0].(map[string]any)
	if row["kind"] != scan.IPAddress || row["target"] != "192.0.2.1" || row["tools"] == nil || row["totals_by_type"] == nil {
		t.Errorf("a scan read back from a case = %v", row)
	}
	if _, err := call("get_case", `{"case":"acme","target":"198.51.100.1"}`); err == nil {
		t.Error("get_case for a target the case does not hold should say so")
	}
	if _, err := call("get_case", `{"case":"nothere"}`); err == nil {
		t.Error("get_case for a case that does not exist should say so")
	}
}

func TestMCPCaseChanges(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	call := caller(t, a.mcpTools(false, false))

	day := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	ran := []scan.ToolResult{{Tool: "subfinder", Status: scan.OK}}
	sub := func(names ...string) []scan.Finding {
		var out []scan.Finding
		for _, n := range names {
			out = append(out, scan.Finding{Type: scan.Subdomain, Value: n, Sources: []string{"subfinder"}})
		}
		return out
	}
	for i, found := range [][]scan.Finding{sub("a.example.com"), sub("a.example.com", "b.example.com"), sub("b.example.com", "c.example.com")} {
		rep := &scan.Report{Kind: scan.Domain, Target: "example.com", StartedAt: day.Add(time.Duration(i) * 24 * time.Hour), Tools: ran, Findings: found}
		if _, err := cases.Save(paths.Cases(), "watch", rep); err != nil {
			t.Fatal(err)
		}
	}
	once := &scan.Report{Kind: scan.Username, Target: "johndoe", StartedAt: day, Tools: ran}
	if _, err := cases.Save(paths.Cases(), "watch", once); err != nil {
		t.Fatal(err)
	}

	values := func(list any) string {
		var out []string
		for _, f := range list.([]any) {
			out = append(out, f.(map[string]any)["value"].(string))
		}
		return strings.Join(out, " ")
	}
	out, err := call("case_changes", `{"case":"watch"}`)
	if err != nil {
		t.Fatal(err)
	}
	changes := out["changes"].([]any)
	if len(changes) != 1 || out["scanned_once"] == nil {
		t.Fatalf("case_changes = %v; want example.com compared and johndoe counted", out)
	}
	c := changes[0].(map[string]any)
	if c["target"] != "example.com" || values(c["added"]) != "c.example.com" || values(c["removed"]) != "a.example.com" {
		t.Errorf("change = %v", c)
	}

	// Against the first scan, b is new too. The target may be written another way.
	out, err = call("case_changes", `{"case":"watch","baseline":true,"target":"Example.COM"}`)
	if err != nil {
		t.Fatal(err)
	}
	if c := out["changes"].([]any)[0].(map[string]any); values(c["added"]) != "b.example.com c.example.com" {
		t.Errorf("baseline change = %v", c)
	}
	if _, err := call("case_changes", `{"case":"watch","target":"johndoe"}`); err == nil {
		t.Error("a target scanned once has nothing to compare, and case_changes should say so")
	}

	// get_case caps what it returns per type and says so.
	got, err := call("get_case", `{"case":"watch","target":"example.com","limit":1}`)
	if err != nil {
		t.Fatal(err)
	}
	last := got["scans"].([]any)[2].(map[string]any)
	if len(last["findings"].([]any)) != 1 || last["truncated"] == nil || last["totals_by_type"].(map[string]any)["subdomain"] != float64(2) {
		t.Errorf("capped scan = %v", last)
	}
}

// What a client is told about each tool decides whether it asks its user
// before a call, so the hints must not promise more than is true.
func TestMCPToolHints(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	tools := map[string]mcp.Tool{}
	for _, tool := range a.mcpTools(true, true) {
		tools[tool.Name] = tool
		if tool.Title == "" {
			t.Errorf("%s has no title", tool.Name)
		}
	}
	for _, name := range []string{"list_tools", "list_cases", "get_case", "case_changes"} {
		if tool := tools[name]; !tool.ReadOnly || !tool.Local {
			t.Errorf("%s reads what is on this machine: ReadOnly=%v Local=%v", name, tool.ReadOnly, tool.Local)
		}
	}
	if tool := tools["scan"]; !tool.ReadOnly || tool.Local {
		t.Errorf("scan changes nothing here and reaches the internet: ReadOnly=%v Local=%v", tool.ReadOnly, tool.Local)
	}
	// A tool run with its own arguments can write anywhere.
	if tool := tools["run_tool"]; tool.ReadOnly || tool.Additive || tool.Local {
		t.Errorf("run_tool must carry no reassurance: %+v", tool)
	}
	for _, name := range []string{"save_to_case", "install_tool"} {
		if tool := tools[name]; tool.ReadOnly || !tool.Additive {
			t.Errorf("%s adds and never removes: ReadOnly=%v Additive=%v", name, tool.ReadOnly, tool.Additive)
		}
	}
}

// Over the wire: a scan reports each tool as it finishes to a client that
// asked, and its result is also sent as an object.
func TestMCPScanReportsProgress(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	installed(t, a, "cdncheck", registry.GitHub)
	srv := &mcp.Server{Name: "ot", Version: "test", Tools: a.mcpTools(false, false)}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(context.Background(), inR, outW)
		outW.Close()
	}()
	lines := bufio.NewReader(outR)
	recv := func() map[string]any {
		line, err := lines.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("%q is not JSON", line)
		}
		return m
	}
	send := func(msg string) {
		if _, err := io.WriteString(inW, msg+"\n"); err != nil {
			t.Fatal(err)
		}
	}

	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	recv()
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"scan","arguments":{"target":"192.0.2.1"},"_meta":{"progressToken":"p1"}}}`)

	progress := recv()
	p, _ := progress["params"].(map[string]any)
	if progress["method"] != "notifications/progress" || p["progressToken"] != "p1" || p["progress"] != float64(1) || p["total"] != float64(1) ||
		!strings.HasPrefix(p["message"].(string), "cdncheck: ") {
		t.Fatalf("progress = %v", progress)
	}
	result := recv()["result"].(map[string]any)
	structured, _ := result["structuredContent"].(map[string]any)
	if structured["target"] != "192.0.2.1" || structured["scan_id"] == nil {
		t.Errorf("structuredContent = %v", result["structuredContent"])
	}
	inW.Close()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

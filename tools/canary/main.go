// Command canary runs real scans with real tools and reports the tools whose
// results ot could not use: the ones that failed, and above all the ones
// whose output it could not read, which means the tool changed its format.
//
// The unit tests check each parser against output captured once. They cannot
// notice that a tool, or a site it asks, has since changed. This does:
//
//	go build -o ot ./cmd/ot
//	go run ./tools/canary -ot ./ot
//
// It installs the tools it is missing. Every target is one that is safe to
// look up: a reserved example domain, a public resolver, an organisation's
// own account name, and a telephone number and an email address that belong
// to nobody. wafw00f is left out, since it sends requests made to look like
// attacks.
//
// It exits with status 1 if any tool failed or could not be read. A tool that
// ran out of time, or found nothing, is listed and does not fail the run:
// from a shared build machine, both happen for reasons that are not ours.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/otinstaller/otinstaller/internal/scan"
)

// check is one scan to run.
type check struct {
	kind, target string
	// tools, if set, are used in place of the defaults.
	tools []string
}

var checks = []check{
	{kind: scan.Username, target: "github"},
	{kind: scan.Email, target: "nobody@example.com"},
	{kind: scan.Domain, target: "example.com"},
	// The tools a domain scan takes only on request.
	{kind: scan.Domain, target: "example.com", tools: []string{"dnstwist", "httpx", "tlsx"}},
	{kind: scan.Phone, target: "+14155550100"},
	{kind: scan.IPAddress, target: "1.1.1.1"},
	{kind: scan.URL, target: "https://example.com/"},
}

// row is one tool's result in one scan.
type row struct {
	check
	scan.ToolResult
}

// verdict sorts a result into "ok", "warn" or "fail", with the reason.
func verdict(r scan.ToolResult) (string, string) {
	switch {
	case r.Unreadable:
		return "fail", "its output could not be read: " + r.Error
	case r.Status == scan.Failed:
		return "fail", r.Error
	case r.Status != scan.OK:
		return "warn", strings.TrimSpace(r.Status + " " + r.Error)
	case r.Findings == 0:
		note := "found nothing"
		if r.Note != "" {
			note += " (" + r.Note + ")"
		}
		return "warn", note
	}
	return "ok", r.Note
}

// run performs one scan and returns each tool's result.
func run(ctx context.Context, ot string, c check, timeout time.Duration) ([]scan.ToolResult, error) {
	args := []string{"scan", c.kind, c.target, "--json", "--install", "--yes", "--timeout", timeout.String()}
	if len(c.tools) > 0 {
		args = append(args, "--tools", strings.Join(c.tools, ","))
	}
	cmd := exec.CommandContext(ctx, ot, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// ot exits with 1 when no tool succeeded and still prints the report,
	// so the report is what is read, not the exit status.
	runErr := cmd.Run()
	var rep scan.Report
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		tail := strings.TrimSpace(stderr.String())
		if i := strings.LastIndex(tail, "\n"); i >= 0 {
			tail = tail[i+1:]
		}
		return nil, fmt.Errorf("ot printed no report (%v): %s", runErr, tail)
	}
	return rep.Tools, nil
}

// failed reports whether any of the results is one that fails the run.
func failed(results []scan.ToolResult) bool {
	for _, r := range results {
		if v, _ := verdict(r); v == "fail" {
			return true
		}
	}
	return false
}

// table is the report as Markdown.
func table(rows []row, broken []string) string {
	var b strings.Builder
	b.WriteString("| | Scan | Tool | Found | Time | |\n|---|---|---|---|---|---|\n")
	mark := map[string]string{"ok": "✓", "warn": "!", "fail": "✗"}
	for _, r := range rows {
		v, why := verdict(r.ToolResult)
		why = strings.NewReplacer("|", "/", "\n", " ").Replace(why)
		fmt.Fprintf(&b, "| %s | %s %s | %s | %d | %s | %s |\n", mark[v], r.kind, r.target, r.Tool, r.Findings,
			(time.Duration(r.DurationMS) * time.Millisecond).Round(time.Second), why)
	}
	for _, line := range broken {
		fmt.Fprintf(&b, "\n✗ %s\n", line)
	}
	return b.String()
}

func main() {
	ot := flag.String("ot", "./ot", "the ot program to test")
	timeout := flag.Duration("timeout", 10*time.Minute, "how long each tool may run")
	flag.Parse()
	ctx := context.Background()

	var rows []row
	var broken []string
	bad := 0
	for _, c := range checks {
		fmt.Fprintf(os.Stderr, "scanning %s %s %s\n", c.kind, c.target, strings.Join(c.tools, ","))
		results, err := run(ctx, *ot, c, *timeout)
		// One more try: a site that was down for a moment is not a change.
		if err != nil || failed(results) {
			fmt.Fprintln(os.Stderr, "  trying once more")
			if again, err2 := run(ctx, *ot, c, *timeout); err2 == nil {
				results, err = again, nil
			}
		}
		if err != nil {
			broken = append(broken, fmt.Sprintf("%s %s: %v", c.kind, c.target, err))
			bad++
			continue
		}
		for _, r := range results {
			if v, _ := verdict(r); v == "fail" {
				bad++
			}
			rows = append(rows, row{c, r})
		}
	}

	report := table(rows, broken)
	fmt.Print(report)
	// On GitHub Actions the same table goes on the run's summary page.
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintf(f, "## Scan canary\n\n%s\n", report)
			f.Close()
		}
	}
	if bad > 0 {
		fmt.Fprintf(os.Stderr, "\n%d result(s) need a look\n", bad)
		os.Exit(1)
	}
}

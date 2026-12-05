package main

import (
	"strings"
	"testing"

	"github.com/otinstaller/otinstaller/internal/scan"
)

func TestVerdict(t *testing.T) {
	for _, c := range []struct {
		r    scan.ToolResult
		want string
		says string
	}{
		{scan.ToolResult{Tool: "dnsx", Status: scan.OK, Findings: 4}, "ok", ""},
		// A change in a tool's output is what the canary is for.
		{scan.ToolResult{Tool: "dnsx", Status: scan.Failed, Unreadable: true, Error: "could not read dnsx's results"}, "fail", "could not be read"},
		{scan.ToolResult{Tool: "dnsx", Status: scan.Failed, Error: "flag provided but not defined"}, "fail", "not defined"},
		// A slow site or a rate limit on a shared machine is not our change.
		{scan.ToolResult{Tool: "maigret", Status: scan.TimedOut, Error: "stopped after 4m0s"}, "warn", "timeout"},
		{scan.ToolResult{Tool: "holehe", Status: scan.OK, Note: "90 of 120 sites rate-limited the check"}, "warn", "rate-limited"},
	} {
		got, why := verdict(c.r)
		if got != c.want || !strings.Contains(why, c.says) {
			t.Errorf("verdict(%+v) = %s, %q; want %s mentioning %q", c.r, got, why, c.want, c.says)
		}
	}
}

func TestChecksCoverEveryToolButTheIntrusiveOne(t *testing.T) {
	used := map[string]bool{}
	for _, c := range checks {
		if !scan.IsKind(c.kind) {
			t.Errorf("unknown kind %q", c.kind)
		}
		if _, err := scan.Normalize(c.kind, c.target); err != nil {
			t.Errorf("%s %s: %v", c.kind, c.target, err)
		}
		adapters, err := scan.For(c.kind, c.tools)
		if err != nil {
			t.Errorf("%s %s with %v: %v", c.kind, c.target, c.tools, err)
		}
		for _, ad := range adapters {
			used[ad.Tool] = true
		}
	}
	if used["wafw00f"] {
		t.Error("wafw00f sends requests that look like attacks; it must not run against a site that has not agreed")
	}
	for _, ad := range scan.Adapters {
		if !used[ad.Tool] && ad.Tool != "wafw00f" {
			t.Errorf("%s is run by no check, so a change in its output would go unnoticed", ad.Tool)
		}
	}
}

func TestTable(t *testing.T) {
	rows := []row{
		{check{kind: scan.Domain, target: "example.com"}, scan.ToolResult{Tool: "dnsx", Status: scan.OK, Findings: 4, DurationMS: 1600}},
		{check{kind: scan.Domain, target: "example.com"}, scan.ToolResult{Tool: "subfinder", Status: scan.Failed, Unreadable: true, Error: "a | b\nc"}},
	}
	got := table(rows, []string{"phone +14155550100: ot printed no report"})
	for _, want := range []string{
		"| ✓ | domain example.com | dnsx | 4 | 2s |  |",
		"| ✗ | domain example.com | subfinder | 0 | 0s | its output could not be read: a / b c |",
		"✗ phone +14155550100: ot printed no report",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the table is missing %q:\n%s", want, got)
		}
	}
}

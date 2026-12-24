package cli

import (
	"testing"
	"time"

	"github.com/otinstaller/otinstaller/internal/scan"
	"github.com/otinstaller/otinstaller/internal/telemetry"
)

func TestCaseChanges(t *testing.T) {
	day := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	sub := func(names ...string) []scan.Finding {
		var out []scan.Finding
		for _, n := range names {
			out = append(out, scan.Finding{Type: scan.Subdomain, Value: n, Sources: []string{"subfinder"}})
		}
		return out
	}
	ran := []scan.ToolResult{{Tool: "subfinder", Status: scan.OK}}
	// Oldest first, as a case is loaded.
	reports := []*scan.Report{
		{Kind: scan.Domain, Target: "example.com", StartedAt: day, Tools: ran, Findings: sub("a.example.com")},
		{Kind: scan.Username, Target: "johndoe", StartedAt: day.Add(time.Hour), Tools: ran},
		{Kind: scan.Domain, Target: "example.com", StartedAt: day.Add(24 * time.Hour), Tools: ran, Findings: sub("a.example.com", "b.example.com")},
		{Kind: scan.Domain, Target: "example.com", StartedAt: day.Add(48 * time.Hour), Tools: ran, Findings: sub("b.example.com", "c.example.com")},
	}

	changes, once := caseChanges(reports, false)
	if len(changes) != 1 || once != 1 {
		t.Fatalf("got %d change(s) and %d single scan(s); want example.com compared and johndoe counted", len(changes), once)
	}
	c := changes[0]
	if !c.From.Equal(day.Add(24*time.Hour)) || !c.To.Equal(day.Add(48*time.Hour)) {
		t.Errorf("compared %s with %s; want the newest scan and the one before it", c.From, c.To)
	}
	if len(c.Added) != 1 || c.Added[0].Value != "c.example.com" || len(c.Removed) != 1 || c.Removed[0].Value != "a.example.com" {
		t.Errorf("change = +%v -%v", c.Added, c.Removed)
	}

	// Against the first scan, b is new too.
	changes, _ = caseChanges(reports, true)
	if c := changes[0]; !c.From.Equal(day) || len(c.Added) != 2 {
		t.Errorf("baseline change = from %s, +%v", c.From, c.Added)
	}

	if got := onlyTarget(changes, " Example.COM. "); len(got) != 1 {
		t.Errorf("onlyTarget did not find example.com written another way: %v", got)
	}
	if got := onlyTarget(changes, "example.org"); len(got) != 0 {
		t.Errorf("onlyTarget(example.org) = %v", got)
	}
}

func TestDescribeFinding(t *testing.T) {
	for want, f := range map[string]scan.Finding{
		"www.example.com":                   {Type: scan.Subdomain, Value: "www.example.com"},
		"DMARC policy: reject":              {Type: scan.Fact, Name: "DMARC policy", Value: "reject"},
		"MX mx.example.com":                 {Type: scan.DNSRecord, Name: "MX", Value: "mx.example.com"},
		"GitHub https://github.com/johndoe": {Type: scan.Account, Name: "GitHub", Value: "https://github.com/johndoe"},
	} {
		if got := describeFinding(f); got != want {
			t.Errorf("describeFinding = %q; want %q", got, want)
		}
	}
}

func TestCaseMistakesAreTheUsersAndNotFaults(t *testing.T) {
	t.Setenv("OT_HOME", t.TempDir())
	a := &app{}
	for _, args := range [][]string{{"show", "nope"}, {"show", "no/pe"}, {"export", "nope"}, {"export", "nope", "-o", "x.md"}, {"diff", "nope"}} {
		cmd := a.caseCmd()
		cmd.SetArgs(args)
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		if err := cmd.Execute(); telemetry.Kind(err) != "usage" {
			t.Errorf("ot case %v: kind %q (%v); want usage", args, telemetry.Kind(err), err)
		}
	}
}

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/scan"
	"github.com/otinstaller/otinstaller/internal/telemetry"
)

// reporting gives a an app that reports, in a home where the notice has
// been shown, and returns a function that reads what is waiting to be sent.
func reporting(t *testing.T, a *app) func() []telemetry.Event {
	t.Helper()
	for _, k := range []string{"OT_TELEMETRY", "DO_NOT_TRACK", "OT_PROXY", "CI"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	// An address nothing listens on: these tests read the queue, not the site.
	t.Setenv("OT_TELEMETRY_URL", "http://127.0.0.1:9/v1/telemetry")
	a.version = "1.2.3"
	telemetry.Notice(paths.Telemetry())
	a.usage = telemetry.NewRecorder(paths.Telemetry(), paths.TelemetryQueue(), a.version)
	if a.usage == nil {
		t.Fatal("no recorder although reports are on")
	}
	return func() []telemetry.Event {
		t.Helper()
		a.usage.Save()
		var out []telemetry.Event
		for _, line := range telemetry.Waiting(paths.TelemetryQueue()) {
			var e telemetry.Event
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatal(err)
			}
			if e.Event != telemetry.EvFirstRun {
				out = append(out, e)
			}
		}
		telemetry.Clear(paths.TelemetryQueue())
		return out
	}
}

// command builds `ot <words>` as cobra would have found it.
func command(words ...string) *cobra.Command {
	cmd := &cobra.Command{Use: "ot"}
	for _, w := range words {
		child := &cobra.Command{Use: w, Run: func(*cobra.Command, []string) {}}
		cmd.AddCommand(child)
		cmd = child
	}
	proxyFlags(cmd)
	cmd.Flags().Bool("json", false, "")
	cmd.Flags().String("case", "", "")
	return cmd
}

func TestPublicToolNamesOnlyWhatTheRegistryPublishes(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	for _, c := range []struct{ name, version, wantName, wantVersion string }{
		{"sherlock", "0.16.2", "sherlock", "0.16.2"},
		{"Sherlock", "", "sherlock", ""},
		// acme is a manifest in the user's own registry directory.
		{"acme", "1.0.0", "(local)", ""},
		{"never-heard-of-it", "1.0.0", "(local)", ""},
		// A version that is not shaped like one could be anything typed.
		{"sherlock", "jane@example.com", "sherlock", ""},
		{"sherlock", "a version with spaces", "sherlock", ""},
	} {
		name, version := a.publicTool(c.name, c.version)
		if name != c.wantName || version != c.wantVersion {
			t.Errorf("publicTool(%q, %q) = %q, %q; want %q, %q", c.name, c.version, name, version, c.wantName, c.wantVersion)
		}
	}
}

func TestAnInstallIsReportedWithoutWhatIsTheUsersOwn(t *testing.T) {
	u := newUpstream(t, "1.0.0", "1.1.0")
	a := otWith(t, u, "1.0.0")
	waiting := reporting(t, a)
	ctx := context.Background()

	if _, err := a.install(ctx, "acme", installOpts{}); err != nil {
		t.Fatal(err)
	}
	got := waiting()
	if len(got) != 1 {
		t.Fatalf("an install recorded %d events; want 1: %+v", len(got), got)
	}
	e := got[0]
	if e.Event != telemetry.EvToolInstall || e.Tool != "(local)" || e.Version != "" || e.Method != "github" ||
		e.Action != "install" || e.Pin != "pin" || e.Status != telemetry.StOK {
		t.Errorf("the install was reported as %+v", e)
	}

	// Installing what is already there is not an install.
	a.install(ctx, "acme", installOpts{})
	if got := waiting(); len(got) != 0 {
		t.Errorf("a second install of the same version recorded %+v", got)
	}

	a.install(ctx, "acme", installOpts{version: "1.1.0"})
	if got := waiting(); len(got) != 1 || got[0].Action != "update" || got[0].Pin != "chosen" {
		t.Errorf("an update to a chosen version was reported as %+v", got)
	}
	a.install(ctx, "acme", installOpts{force: true, version: "1.1.0"})
	if got := waiting(); len(got) != 1 || got[0].Action != "reinstall" {
		t.Errorf("a forced install was reported as %+v", got)
	}

	// A failure says what kind, and never the message.
	_, err := a.install(ctx, "acme", installOpts{version: "9.9.9"})
	if err == nil {
		t.Fatal("install of a missing version reported success")
	}
	got = waiting()
	if len(got) != 1 || got[0].Status != telemetry.StFailed || got[0].ErrorType != "not_found" || !strings.Contains(got[0].ErrorChain, ":404") {
		t.Fatalf("a failed install was reported as %+v", got)
	}
	data, _ := json.Marshal(got[0])
	if strings.Contains(string(data), "9.9.9") || strings.Contains(string(data), "127.0.0.1") {
		t.Errorf("the report holds what was typed or where it was fetched from: %s", data)
	}

	// A name that is no tool is a mistake in typing, not an install.
	a.install(ctx, "sherlok", installOpts{})
	if got := waiting(); len(got) != 0 {
		t.Errorf("an unknown tool recorded %+v", got)
	}

	if err := a.remove(ctx, "acme"); err != nil {
		t.Fatal(err)
	}
	if got := waiting(); len(got) != 1 || got[0].Event != telemetry.EvToolRemove || got[0].Tool != "(local)" {
		t.Errorf("a removal was reported as %+v", got)
	}
}

func TestScansAreCountedByToolAndKind(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	waiting := reporting(t, a)

	for i := 0; i < 3; i++ {
		a.noteScan(&scan.Report{Kind: scan.Domain, Target: "secret-target.example", Tools: []scan.ToolResult{
			{Tool: "subfinder", Status: scan.OK, Findings: 40, DurationMS: 1000},
			{Tool: "dnsx", Status: scan.Failed, Unreadable: i == 0, DurationMS: 10, Kind: "network", Err: errors.New("no route to secret-target.example")},
			{Tool: "theharvester", Status: scan.Skipped},
		}})
	}
	a.noteScan(&scan.Report{Kind: scan.IPAddress, Target: "203.0.113.7", Tools: []scan.ToolResult{
		{Tool: "dnsx", Status: scan.TimedOut, DurationMS: 5000},
	}})
	a.finishUsage(command("scan"), nil, time.Now())

	got := waiting()
	if len(got) != 4 {
		t.Fatalf("recorded %d events; want three tool counts and the command: %+v", len(got), got)
	}
	by := map[string]telemetry.Event{}
	for _, e := range got {
		by[e.Event+" "+e.ScanKind+" "+e.Tool] = e
	}
	if e := by["scan_tool domain subfinder"]; e.Runs != 3 || e.Found != 3 || e.Failed != 0 || e.Status != telemetry.StOK || e.DurationMS != 3000 {
		t.Errorf("subfinder was counted as %+v", e)
	}
	if e := by["scan_tool domain dnsx"]; e.Runs != 3 || e.Failed != 2 || e.Unreadable != 1 || e.Found != 0 || e.Status != telemetry.StFailed || e.ErrorType != "network" {
		t.Errorf("dnsx on domains was counted as %+v", e)
	}
	if e := by["scan_tool ip dnsx"]; e.Runs != 1 || e.TimedOut != 1 {
		t.Errorf("dnsx on an address was counted as %+v", e)
	}
	// A tool that was left out did not run, so it has no count.
	if _, ok := by["scan_tool domain theharvester"]; ok {
		t.Error("a skipped tool was counted")
	}
	data, _ := json.Marshal(got)
	for _, secret := range []string{"secret-target", "203.0.113.7"} {
		if strings.Contains(string(data), secret) {
			t.Errorf("the reports hold %q: %s", secret, data)
		}
	}
}

func TestACommandIsReportedByNameFlagsAndOutcome(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	waiting := reporting(t, a)

	cmd := command("case", "diff")
	cmd.Flags().Set("json", "true")
	cmd.Flags().Set("case", "an investigation about jane")
	a.finishUsage(cmd, nil, time.Now().Add(-2*time.Second))
	got := waiting()
	if len(got) != 1 {
		t.Fatalf("recorded %+v", got)
	}
	e := got[0]
	if e.Command != "case diff" || strings.Join(e.Flags, ",") != "case,json" || e.Status != telemetry.StOK || e.DurationMS < 2000 {
		t.Errorf("the command was reported as %+v", e)
	}
	if data, _ := json.Marshal(e); strings.Contains(string(data), "jane") {
		t.Errorf("a flag's value was reported: %s", data)
	}

	// An error of ot's own is a failure, with its kind and not its words.
	a.finishUsage(command("scan"), errors.New(`unknown target kind "jane@example.com"`), time.Now())
	if got := waiting(); got[0].Status != telemetry.StFailed || got[0].ErrorType != "validation" {
		t.Errorf("a failed command was reported as %+v", got[0])
	} else if data, _ := json.Marshal(got[0]); strings.Contains(string(data), "jane") {
		t.Errorf("an error message was reported: %s", data)
	}

	// A wrapped tool that exits with a status of its own is not ot failing.
	a.ran = "sherlock"
	a.finishUsage(command("run"), &exitError{code: 3}, time.Now())
	if got := waiting(); got[0].Status != telemetry.StExit || got[0].ErrorType != "" || got[0].Tool != "sherlock" {
		t.Errorf("a tool's own exit status was reported as %+v", got[0])
	}
}

func TestRunsThatReportNothing(t *testing.T) {
	prepare := func(t *testing.T) *app {
		a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
		reporting(t, a)
		a.usage = nil
		return a
	}

	t.Run("commands about reporting and the shell", func(t *testing.T) {
		a := prepare(t)
		for _, name := range []string{"telemetry", "completion", "help", cobra.ShellCompRequestCmd} {
			a.startUsage(command(name))
			if a.usage != nil {
				t.Errorf("ot %s reports", name)
			}
		}
		a.startUsage(command("list"))
		if a.usage == nil {
			t.Error("ot list does not report, in a home that has seen the notice")
		}
	})

	t.Run("a proxy was asked for", func(t *testing.T) {
		a := prepare(t)
		cmd := command("scan")
		cmd.Flags().Set("tor", "true")
		a.startUsage(cmd)
		if a.usage != nil {
			t.Error("a run with --tor reports")
		}
		t.Setenv("OT_PROXY", "socks5h://127.0.0.1:9050")
		a.startUsage(command("install"))
		if a.usage != nil {
			t.Error("a run with OT_PROXY set reports")
		}
	})

	t.Run("reports are off", func(t *testing.T) {
		a := prepare(t)
		t.Setenv("DO_NOT_TRACK", "1")
		a.startUsage(command("install"))
		if a.usage != nil {
			t.Error("a run with DO_NOT_TRACK set reports")
		}
	})

	t.Run("the run that shows the notice", func(t *testing.T) {
		a := prepare(t)
		os.Remove(paths.Telemetry())
		// `ot run` belongs to the tool: it neither shows the notice nor reports.
		a.startUsage(command("run"))
		if a.usage != nil || !telemetry.NoticeOwed(paths.Telemetry()) {
			t.Fatal("ot run reported, or used the notice up, before the notice was shown")
		}
		a.startUsage(command("list"))
		if a.usage != nil {
			t.Error("the run that showed the notice reports")
		}
		if telemetry.NoticeOwed(paths.Telemetry()) {
			t.Fatal("the notice was not recorded as shown")
		}
		a.startUsage(command("list"))
		if a.usage == nil {
			t.Error("the run after the notice does not report")
		}
	})

	t.Run("a development build", func(t *testing.T) {
		a := prepare(t)
		t.Setenv("OT_TELEMETRY_URL", "")
		os.Unsetenv("OT_TELEMETRY_URL")
		a.version = "dev"
		a.startUsage(command("install"))
		if a.usage != nil {
			t.Error("a build from source reports")
		}
	})
}

// The README says what a report can hold. Every event and field has to be
// named there, so the page cannot fall behind the code.
func TestReadmeNamesEveryEventAndField(t *testing.T) {
	readme, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		telemetry.EvCommand, telemetry.EvToolInstall, telemetry.EvToolRemove, telemetry.EvScanTool,
		telemetry.EvToolCheck, telemetry.EvCrash, telemetry.EvFirstRun,
	} {
		if !strings.Contains(string(readme), "`"+name+"`") {
			t.Errorf("the README does not describe the %s event", name)
		}
	}
	data, _ := json.Marshal(telemetry.Event{
		ID: "x", Event: "x", Run: "x", TS: "x", OTVersion: "x", CI: true, Command: "x", Flags: []string{"x"}, Installed: 1,
		Tool: "x", Method: "x", Version: "x", Action: "x", Pin: "x", Status: "x", ErrorType: "x", ErrorChain: "x", DurationMS: 1,
		ScanKind: "x", Runs: 1, Failed: 1, TimedOut: 1, Unreadable: 1, Found: 1, PanicType: "x", Message: "x",
		Frames: []telemetry.Frame{{Function: "x"}},
	})
	var fields map[string]any
	json.Unmarshal(data, &fields)
	for field := range fields {
		if !strings.Contains(string(readme), "`"+field+"`") {
			t.Errorf("the README does not say what the field %s holds", field)
		}
	}
}

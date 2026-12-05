package export

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otinstaller/otinstaller/internal/cases"
	"github.com/otinstaller/otinstaller/internal/scan"
)

func report() *scan.Report {
	return &scan.Report{
		Kind: scan.Username, Target: "johndoe", StartedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		Tools: []scan.ToolResult{{Tool: "sherlock", Status: scan.OK, Findings: 2, DurationMS: 61000}},
		Findings: []scan.Finding{
			{Type: scan.Account, Name: "GitHub", Value: "https://github.com/johndoe", Sources: []string{"maigret", "sherlock"}, Details: map[string]string{"fullname": "John"}},
			// Hostile text a scraped profile could contain.
			{Type: scan.Account, Name: `<script>alert(1)</script>`, Value: "javascript:alert(1)", Sources: []string{"sherlock"}, Details: map[string]string{"bio": "=HYPERLINK(\"http://evil\")"}},
		},
	}
}

func TestHTMLEscapesFindings(t *testing.T) {
	var b bytes.Buffer
	if err := HTML(&b, "Case: demo", []*scan.Report{report()}); err != nil {
		t.Fatal(err)
	}
	page := b.String()
	if strings.Contains(page, "<script>alert(1)</script>") {
		t.Error("a finding's name reached the page unescaped")
	}
	if strings.Contains(page, `href="javascript:`) {
		t.Error("a javascript: value became a link")
	}
	if !strings.Contains(page, `<a href="https://github.com/johndoe"`) {
		t.Error("an https value should be a link")
	}
	for _, want := range []string{"Case: demo", "username: johndoe", "Accounts", "maigret, sherlock", "1m1s"} {
		if !strings.Contains(page, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	// Self-contained: nothing fetched from the network when it is opened.
	for _, banned := range []string{"<link", "src=", "@import", "url("} {
		if strings.Contains(page, banned) {
			t.Errorf("page loads an external resource (%q)", banned)
		}
	}
}

func TestCSVGuardsFormulas(t *testing.T) {
	var b bytes.Buffer
	if err := CSV(&b, []*scan.Report{report()}); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(&b).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0][3] != "type" {
		t.Fatalf("rows = %v", rows)
	}
	if rows[1][5] != "https://github.com/johndoe" || rows[1][6] != "maigret sherlock" || rows[1][7] != "fullname=John" {
		t.Errorf("row = %v", rows[1])
	}
	if got := guard("=1+1"); got != "'=1+1" {
		t.Errorf("guard(=1+1) = %q", got)
	}
	if got := guard("@handle"); got != "'@handle" {
		t.Errorf("guard(@handle) = %q", got)
	}
	if got := guard("+14155550100"); got != "'+14155550100" {
		t.Errorf("guard(+1415...) = %q", got)
	}
}

func TestWritePicksFormatByExtension(t *testing.T) {
	dir := t.TempDir()
	reps := []*scan.Report{report()}
	if err := Write(filepath.Join(dir, "r.txt"), "t", reps); err == nil {
		t.Error("Write accepted an unknown extension")
	}
	if _, err := os.Stat(filepath.Join(dir, "r.txt")); err == nil {
		t.Error("a file was created for an unknown format")
	}
	path := filepath.Join(dir, "r.JSON")
	if err := Write(path, "t", reps); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	var back scan.Report // one report is written as an object, like `ot scan --json`
	if err := json.Unmarshal(data, &back); err != nil || back.Target != "johndoe" || len(back.Findings) != 2 {
		t.Errorf("round trip = %+v, %v", back, err)
	}
}

func TestCaseSaveLoadRemove(t *testing.T) {
	root := t.TempDir()
	r1 := report()
	r2 := report()
	r2.Kind, r2.Target, r2.StartedAt = scan.Domain, "example.com", r1.StartedAt.Add(time.Hour)

	for _, r := range []*scan.Report{r2, r1, r1} { // r1 twice in the same second
		if _, err := cases.Save(root, "acme", r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := cases.Load(root, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("loaded %d reports; a same-second scan must not overwrite another", len(got))
	}
	if got[2].Kind != scan.Domain {
		t.Error("reports should come back oldest first")
	}
	list, _ := cases.List(root)
	if len(list) != 1 || list[0].Scans != 3 || list[0].Findings != 6 {
		t.Errorf("List = %+v", list)
	}

	for _, bad := range []string{"../escape", "a/b", `a\b`, "", ".."} {
		if _, err := cases.Save(root, bad, r1); err == nil {
			t.Errorf("Save accepted the case name %q", bad)
		}
		if err := cases.Remove(root, bad); err == nil {
			t.Errorf("Remove accepted the case name %q", bad)
		}
	}
	if err := cases.Remove(root, "acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := cases.Load(root, "acme"); err == nil {
		t.Error("the case still loads after Remove")
	}
}

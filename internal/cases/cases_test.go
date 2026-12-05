package cases

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otinstaller/otinstaller/internal/scan"
)

func report(kind, target string, at time.Time, findings int) *scan.Report {
	r := &scan.Report{Kind: kind, Target: target, StartedAt: at}
	for i := 0; i < findings; i++ {
		r.Findings = append(r.Findings, scan.Finding{Type: scan.Account, Value: target})
	}
	return r
}

func TestSaveLoadListRemove(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cases")
	if list, err := List(root); err != nil || len(list) != 0 {
		t.Fatalf("no cases yet: %v, %v", list, err)
	}
	day := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	later := day.Add(48 * time.Hour)
	if _, err := Save(root, "acme", report(scan.Domain, "acme.example", later, 3)); err != nil {
		t.Fatal(err)
	}
	if _, err := Save(root, "acme", report(scan.Username, "johndoe", day, 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := Save(root, "older", report(scan.Email, "jane@acme.example", day.Add(time.Hour), 1)); err != nil {
		t.Fatal(err)
	}

	reports, err := Load(root, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 2 || reports[0].Target != "johndoe" || reports[1].Target != "acme.example" {
		t.Errorf("Load did not return the reports oldest first: %+v", reports)
	}

	list, err := List(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "acme" || list[0].Scans != 2 || list[0].Findings != 5 || !list[0].LastScan.Equal(later) || list[1].Name != "older" {
		t.Errorf("List = %+v; want acme (2 scans, 5 findings) before older", list)
	}

	if err := Remove(root, "acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root, "acme"); err == nil || !strings.Contains(err.Error(), "no case named") {
		t.Errorf("Load of a removed case: %v", err)
	}
	if err := Remove(root, "acme"); err == nil {
		t.Error("Remove of a case that is gone reported success")
	}
}

func TestTwoScansInTheSameSecondAreBothKept(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	first, err := Save(root, "acme", report(scan.Username, "johndoe", at, 1))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Save(root, "acme", report(scan.Username, "johndoe", at, 4))
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("both scans were written to %s", first)
	}
	if reports, _ := Load(root, "acme"); len(reports) != 2 {
		t.Errorf("the case holds %d reports; want 2", len(reports))
	}
}

func TestACaseNameCannotLeaveTheCasesDirectory(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cases")
	outside := filepath.Join(filepath.Dir(root), "keep")
	os.MkdirAll(outside, 0o755)
	for _, name := range []string{"..", "../keep", "a/b", `a\b`, "", ".hidden/..", strings.Repeat("a", 65), "name with space"} {
		if _, err := Save(root, name, report(scan.Username, "x", time.Now(), 0)); err == nil {
			t.Errorf("Save accepted the case name %q", name)
		}
		if _, err := Load(root, name); err == nil {
			t.Errorf("Load accepted the case name %q", name)
		}
		if err := Remove(root, name); err == nil {
			t.Errorf("Remove accepted the case name %q", name)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("a directory outside the cases directory was removed")
	}
}

func TestATargetCannotChooseItsFileName(t *testing.T) {
	root := t.TempDir()
	path, err := Save(root, "acme", report(scan.Username, `../../evil\..\name`, time.Now(), 0))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) != filepath.Join(root, "acme") {
		t.Errorf("the report was written to %s, outside its case", path)
	}
}

func TestAnUnreadableReportIsNamed(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "acme"), 0o755)
	os.WriteFile(filepath.Join(root, "acme", "broken.json"), []byte("{"), 0o644)
	os.WriteFile(filepath.Join(root, "acme", "notes.txt"), []byte("not a report"), 0o644)
	if _, err := Load(root, "acme"); err == nil || !strings.Contains(err.Error(), "broken.json") {
		t.Errorf("err = %v; want it to name broken.json", err)
	}
}

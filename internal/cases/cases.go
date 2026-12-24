// Package cases keeps scan reports grouped under a case name, so the work
// on one investigation can be reviewed and exported later.
//
// A case is a directory of JSON reports under ~/.ot/cases. Nothing leaves
// the machine.
package cases

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/otinstaller/otinstaller/internal/scan"
)

// nameError is a case name that is not one, or that no case has.
type nameError struct{ msg string }

func (e *nameError) Error() string { return e.msg }

// ErrorKind is the kind a usage report names: a slip of the user's.
func (e *nameError) ErrorKind() string { return "usage" }

func misnamed(format string, args ...any) error { return &nameError{fmt.Sprintf(format, args...)} }

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidName reports whether name can be used as a case name. The rule also
// keeps a name from ever pointing outside the cases directory.
func ValidName(name string) error {
	if !nameRE.MatchString(name) || strings.Contains(name, "..") {
		return misnamed("%q is not a valid case name: use letters, digits, '.', '_' and '-'", name)
	}
	return nil
}

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// Save writes a report into a case and returns the file's path.
func Save(root, name string, rep *scan.Report) (string, error) {
	if err := ValidName(name); err != nil {
		return "", err
	}
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	slug := strings.Trim(unsafeChars.ReplaceAllString(rep.Target, "_"), "_.")
	if len(slug) > 60 {
		slug = slug[:60]
	}
	base := fmt.Sprintf("%s-%s-%s", rep.StartedAt.UTC().Format("20060102T150405Z"), rep.Kind, slug)
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return "", err
	}
	// Two scans of one target in the same second must not overwrite.
	path := filepath.Join(dir, base+".json")
	for i := 2; ; i++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, fs.ErrExist) {
			path = filepath.Join(dir, fmt.Sprintf("%s-%d.json", base, i))
			continue
		}
		if err != nil {
			return "", err
		}
		_, werr := f.Write(data)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		return path, werr
	}
}

// Summary describes one case.
type Summary struct {
	Name     string    `json:"name"`
	Scans    int       `json:"scans"`
	Findings int       `json:"findings"`
	LastScan time.Time `json:"last_scan"`
}

// List returns every case, most recently used first.
func List(root string) ([]Summary, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Summary
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		reports, err := Load(root, e.Name())
		if err != nil {
			return nil, err
		}
		s := Summary{Name: e.Name(), Scans: len(reports)}
		for _, r := range reports {
			s.Findings += len(r.Findings)
			if r.StartedAt.After(s.LastScan) {
				s.LastScan = r.StartedAt
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastScan.After(out[j].LastScan) })
	return out, nil
}

// Load returns a case's reports, oldest first.
func Load(root, name string) ([]*scan.Report, error) {
	if err := ValidName(name); err != nil {
		return nil, err
	}
	dir := filepath.Join(root, name)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, misnamed("there is no case named %q; `ot case list` shows the ones you have", name)
	}
	if err != nil {
		return nil, err
	}
	var out []*scan.Report
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		var rep scan.Report
		if err := json.Unmarshal(data, &rep); err != nil {
			return nil, fmt.Errorf("%s in case %s is not a readable report: %w", e.Name(), name, err)
		}
		out = append(out, &rep)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt.Before(out[j].StartedAt) })
	return out, nil
}

// Remove deletes a case and its reports.
func Remove(root, name string) error {
	if err := ValidName(name); err != nil {
		return err
	}
	dir := filepath.Join(root, name)
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return misnamed("there is no case named %q", name)
	}
	return os.RemoveAll(dir)
}

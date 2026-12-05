// Package export writes scan reports as JSON, CSV or a self-contained
// HTML page.
package export

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/otinstaller/otinstaller/internal/scan"
)

// Formats lists the file extensions Write understands.
var Formats = []string{".html", ".json", ".csv"}

// Write saves reports to path in the format its extension names.
func Write(path, title string, reports []*scan.Report) error {
	ext := strings.ToLower(filepath.Ext(path))
	var render func(io.Writer) error
	switch ext {
	case ".json":
		render = func(w io.Writer) error { return JSON(w, reports) }
	case ".csv":
		render = func(w io.Writer) error { return CSV(w, reports) }
	case ".html", ".htm":
		render = func(w io.Writer) error { return HTML(w, title, reports) }
	default:
		return fmt.Errorf("cannot tell the format of %q: use a name ending in %s", path, strings.Join(Formats, ", "))
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := render(f); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// JSON writes one report as an object and several as an array.
func JSON(w io.Writer, reports []*scan.Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if len(reports) == 1 {
		return enc.Encode(reports[0])
	}
	return enc.Encode(reports)
}

// CSV writes one row per finding.
func CSV(w io.Writer, reports []*scan.Report) error {
	cw := csv.NewWriter(w)
	cw.Write([]string{"scanned_at", "kind", "target", "type", "name", "value", "found_by", "details"})
	for _, r := range reports {
		for _, f := range r.Findings {
			cw.Write([]string{
				r.StartedAt.UTC().Format(time.RFC3339), r.Kind, r.Target,
				f.Type, guard(f.Name), guard(f.Value), strings.Join(f.Sources, " "), guard(detailText(f)),
			})
		}
	}
	cw.Flush()
	return cw.Error()
}

// guard keeps a spreadsheet from running a cell as a formula: findings are
// text scraped from the internet, and a value may begin with "=" or "@".
func guard(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func detailText(f scan.Finding) string {
	keys := make([]string, 0, len(f.Details))
	for k := range f.Details {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + f.Details[k]
	}
	return strings.Join(parts, "; ")
}

var typeTitles = map[string]string{
	scan.Account: "Accounts", scan.Registration: "Registered on", scan.Subdomain: "Subdomains",
	scan.EmailAddr: "Email addresses", scan.IP: "IP addresses", scan.Lookalike: "Registered look-alike domains",
	scan.PhoneInfo: "Number details", scan.SearchLink: "Prepared web searches",
}

var typeOrder = []string{scan.Account, scan.Registration, scan.Subdomain, scan.EmailAddr, scan.IP, scan.Lookalike, scan.PhoneInfo, scan.SearchLink}

type htmlRow struct {
	Name, Value, Link, Sources, Details string
}

type htmlSection struct {
	Title   string
	HasName bool
	Rows    []htmlRow
}

type htmlScan struct {
	Kind, Target, When string
	Tools              []scan.ToolResult
	Total              int
	Sections           []htmlSection
}

// HTML writes a single page with no external resources, so it can be
// emailed or archived as one file.
func HTML(w io.Writer, title string, reports []*scan.Report) error {
	var scans []htmlScan
	total := 0
	for _, r := range reports {
		hs := htmlScan{Kind: r.Kind, Target: r.Target, When: r.StartedAt.UTC().Format("2 Jan 2006 15:04 UTC"), Tools: r.Tools, Total: len(r.Findings)}
		total += len(r.Findings)
		byType := map[string][]scan.Finding{}
		for _, f := range r.Findings {
			byType[f.Type] = append(byType[f.Type], f)
		}
		for _, typ := range typeOrder {
			list := byType[typ]
			if len(list) == 0 {
				continue
			}
			sec := htmlSection{Title: typeTitles[typ]}
			for _, f := range list {
				row := htmlRow{Name: f.Name, Value: f.Value, Sources: strings.Join(f.Sources, ", "), Details: detailText(f)}
				if strings.HasPrefix(f.Value, "https://") || strings.HasPrefix(f.Value, "http://") {
					row.Link = f.Value
				}
				if f.Name != "" {
					sec.HasName = true
				}
				sec.Rows = append(sec.Rows, row)
			}
			hs.Sections = append(hs.Sections, sec)
		}
		scans = append(scans, hs)
	}
	return page.Execute(w, map[string]any{
		"Title":     title,
		"Generated": time.Now().UTC().Format("2 Jan 2006 15:04 UTC"),
		"Scans":     scans,
		"Total":     total,
	})
}

var page = template.Must(template.New("report").Funcs(template.FuncMap{
	"seconds": func(ms int64) string { return (time.Duration(ms) * time.Millisecond).Round(time.Second).String() },
}).Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>{{.Title}}</title>
<style>
:root { --bg:#fff; --fg:#1a1d21; --muted:#667085; --line:#e4e7ec; --soft:#f6f7f9; --accent:#0b6bcb; --ok:#127a3c; --bad:#b42318; --warn:#93600a; }
@media (prefers-color-scheme: dark) {
  :root { --bg:#111418; --fg:#e6e8eb; --muted:#98a2b3; --line:#2a2f36; --soft:#181c21; --accent:#6cb2ff; --ok:#5fd08a; --bad:#ff8a80; --warn:#f0c36a; }
}
* { box-sizing: border-box; }
body { margin:0; background:var(--bg); color:var(--fg); font:15px/1.5 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif; }
main { max-width:1100px; margin:0 auto; padding:32px 16px 64px; }
h1 { font-size:26px; margin:0 0 4px; }
h2 { font-size:20px; margin:40px 0 4px; padding-top:24px; border-top:1px solid var(--line); overflow-wrap:anywhere; }
h3 { font-size:15px; margin:24px 0 8px; }
.muted { color:var(--muted); }
.count { color:var(--muted); font-weight:400; }
.tools { display:flex; flex-wrap:wrap; gap:8px; margin:12px 0 0; padding:0; list-style:none; }
.tools li { background:var(--soft); border:1px solid var(--line); border-radius:6px; padding:4px 10px; font-size:13px; }
.ok { color:var(--ok); } .failed { color:var(--bad); } .timeout, .cancelled { color:var(--warn); }
.scroll { overflow-x:auto; border:1px solid var(--line); border-radius:8px; }
table { border-collapse:collapse; width:100%; font-size:14px; }
th, td { text-align:left; padding:7px 12px; border-bottom:1px solid var(--line); vertical-align:top; }
th { background:var(--soft); font-size:12px; text-transform:uppercase; letter-spacing:.04em; color:var(--muted); white-space:nowrap; }
tr:last-child td { border-bottom:0; }
td.v { overflow-wrap:anywhere; min-width:220px; }
td.d { color:var(--muted); font-size:13px; overflow-wrap:anywhere; }
a { color:var(--accent); text-decoration:none; } a:hover { text-decoration:underline; }
</style>
</head>
<body>
<main>
<h1>{{.Title}}</h1>
<p class="muted">{{len .Scans}} scan{{if ne (len .Scans) 1}}s{{end}}, {{.Total}} finding{{if ne .Total 1}}s{{end}}. Generated {{.Generated}} by ot.</p>
{{range .Scans}}
<h2>{{.Kind}}: {{.Target}} <span class="count">({{.Total}})</span></h2>
<p class="muted">Scanned {{.When}}</p>
<ul class="tools">
{{range .Tools}}<li><strong>{{.Tool}}</strong> <span class="{{.Status}}">{{.Status}}</span> · {{.Findings}} found · {{seconds .DurationMS}}{{if .Note}} · {{.Note}}{{end}}{{if .Error}} · {{.Error}}{{end}}</li>
{{end}}</ul>
{{if not .Sections}}<p>No findings.</p>{{end}}
{{range .Sections}}
<h3>{{.Title}} <span class="count">({{len .Rows}})</span></h3>
<div class="scroll"><table>
<thead><tr>{{if .HasName}}<th>Name</th>{{end}}<th>Value</th><th>Found by</th><th>Details</th></tr></thead>
<tbody>
{{$named := .HasName}}{{range .Rows}}<tr>{{if $named}}<td>{{.Name}}</td>{{end}}<td class="v">{{if .Link}}<a href="{{.Link}}" rel="noopener noreferrer nofollow">{{.Value}}</a>{{else}}{{.Value}}{{end}}</td><td>{{.Sources}}</td><td class="d">{{.Details}}</td></tr>
{{end}}</tbody>
</table></div>
{{end}}
{{end}}
</main>
</body>
</html>
`))

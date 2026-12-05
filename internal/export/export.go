// Package export writes scan reports as JSON, CSV, Markdown or a
// self-contained HTML page.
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
var Formats = []string{".html", ".md", ".json", ".csv"}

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
	case ".md":
		render = func(w io.Writer) error { return Markdown(w, title, reports) }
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

// JSONList writes the reports as an array, however many there are.
func JSONList(w io.Writer, reports []*scan.Report) error {
	if reports == nil {
		reports = []*scan.Report{}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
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

// A link is a finding that turned up in the scans of more than one target:
// two domains on one address, two addresses with one host name.
type link struct {
	Type, Finding string
	Targets       []string
}

// linkTypes are the finding types worth pointing out when targets share
// them. Facts and technologies are left out: half the web shares a CDN.
var linkTypes = map[string]bool{
	scan.Account: true, scan.DNSRecord: true, scan.Hostname: true, scan.Subdomain: true,
	scan.EmailAddr: true, scan.IP: true, scan.Lookalike: true,
}

// links returns the findings shared by scans of different targets, in the
// order reports list their types.
func links(reports []*scan.Report) []link {
	type entry struct {
		f       scan.Finding
		targets []string
	}
	found := map[string]*entry{}
	var order []string
	for _, r := range reports {
		target := r.Kind + " " + r.Target
		for _, f := range r.Findings {
			if !linkTypes[f.Type] {
				continue
			}
			k := scan.Key(f)
			e, ok := found[k]
			if !ok {
				e = &entry{f: f}
				found[k] = e
				order = append(order, k)
			}
			seen := false
			for _, t := range e.targets {
				seen = seen || t == target
			}
			if !seen {
				e.targets = append(e.targets, target)
			}
		}
	}
	var out []link
	for _, k := range order {
		if e := found[k]; len(e.targets) > 1 {
			text := e.f.Value
			if e.f.Name != "" {
				text = e.f.Name + " " + e.f.Value
			}
			out = append(out, link{scan.Title(e.f.Type), text, e.targets})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return titleOrder(out[i].Type) < titleOrder(out[j].Type) })
	return out
}

// titleOrder is the position of a finding type's heading in a report.
func titleOrder(title string) int {
	for i, t := range scan.Types {
		if scan.Title(t) == title {
			return i
		}
	}
	return len(scan.Types)
}

// toolSummary says how the tools of a scan fared, in a few words.
func toolSummary(tools []scan.ToolResult) string {
	ok := 0
	for _, t := range tools {
		if t.Status == scan.OK {
			ok++
		}
	}
	if ok == len(tools) {
		return fmt.Sprintf("%d of %d ran", ok, len(tools))
	}
	return fmt.Sprintf("%d of %d ran, %d did not finish", ok, len(tools), len(tools)-ok)
}

type htmlRow struct {
	Name, Value, Link, Sources, Details string
}

type htmlSection struct {
	Title   string
	HasName bool
	Rows    []htmlRow
}

type htmlScan struct {
	ID, Kind, Target, When string
	// Parent is the scan that led to this target, if one did.
	Parent string
	// Proxied is true if the scan's tools ran through a proxy.
	Proxied   bool
	Tools     []scan.ToolResult
	ToolsLine string
	Total     int
	Sections  []htmlSection
}

const timeLayout = "2 Jan 2006 15:04 UTC"

// HTML writes a single page with no external resources, so it can be
// emailed or archived as one file.
func HTML(w io.Writer, title string, reports []*scan.Report) error {
	var scans []htmlScan
	total := 0
	for i, r := range reports {
		hs := htmlScan{
			ID: fmt.Sprintf("scan-%d", i+1), Kind: r.Kind, Target: r.Target, When: r.StartedAt.UTC().Format(timeLayout),
			Tools: r.Tools, ToolsLine: toolSummary(r.Tools), Total: len(r.Findings),
		}
		hs.Proxied = r.Proxied
		if r.Parent != nil {
			hs.Parent = r.Parent.Kind + " " + r.Parent.Target
		}
		total += len(r.Findings)
		byType := map[string][]scan.Finding{}
		for _, f := range r.Findings {
			byType[f.Type] = append(byType[f.Type], f)
		}
		for _, typ := range scan.Types {
			list := byType[typ]
			if len(list) == 0 {
				continue
			}
			sec := htmlSection{Title: scan.Title(typ)}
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
		"Generated": time.Now().UTC().Format(timeLayout),
		"Scans":     scans,
		"Total":     total,
		"Links":     links(reports),
	})
}

// mdEscape keeps text scraped from the internet from being read as
// Markdown: a profile's bio must not be able to add a link or a table cell.
var mdEscape = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", `*`, `\*`, `_`, `\_`, `[`, `\[`, `]`, `\]`, `|`, `\|`,
	`<`, `&lt;`, `>`, `&gt;`, `#`, `\#`, `!`, `\!`,
)

// mdText prepares a value for a Markdown table cell.
func mdText(s string) string {
	return mdEscape.Replace(strings.Join(strings.Fields(s), " "))
}

// mdValue is mdText, except that a plain web address becomes a link.
func mdValue(s string) string {
	if (strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")) && !strings.ContainsAny(s, " \t\r\n<>|`\\") {
		return "<" + s + ">"
	}
	return mdText(s)
}

func mdTable(w io.Writer, headers []string, rows [][]string) {
	fmt.Fprintf(w, "| %s |\n|%s\n", strings.Join(headers, " | "), strings.Repeat(" --- |", len(headers)))
	for _, r := range rows {
		fmt.Fprintf(w, "| %s |\n", strings.Join(r, " | "))
	}
	fmt.Fprintln(w)
}

// Markdown writes the reports as one Markdown document, for notes, a wiki
// or a ticket.
func Markdown(w io.Writer, title string, reports []*scan.Report) error {
	bw := &errWriter{w: w}
	total := 0
	for _, r := range reports {
		total += len(r.Findings)
	}
	fmt.Fprintf(bw, "# %s\n\n%s, %s. Generated %s by ot.\n\n", mdText(title),
		count(len(reports), "scan"), count(total, "finding"), time.Now().UTC().Format(timeLayout))

	if len(reports) > 1 {
		fmt.Fprint(bw, "## Summary\n\n")
		var rows [][]string
		for _, r := range reports {
			from := ""
			if r.Parent != nil {
				from = mdText(r.Parent.Kind + " " + r.Parent.Target)
			}
			rows = append(rows, []string{mdText(r.Target), r.Kind, r.StartedAt.UTC().Format(timeLayout), fmt.Sprint(len(r.Findings)), toolSummary(r.Tools), from})
		}
		mdTable(bw, []string{"Target", "Kind", "Scanned", "Findings", "Tools", "Found by the scan of"}, rows)
		if shared := links(reports); len(shared) > 0 {
			fmt.Fprint(bw, "### Found for more than one target\n\n")
			rows = nil
			for _, l := range shared {
				rows = append(rows, []string{l.Type, mdText(l.Finding), mdText(strings.Join(l.Targets, ", "))})
			}
			mdTable(bw, []string{"Type", "Finding", "Targets"}, rows)
		}
	}

	for _, r := range reports {
		fmt.Fprintf(bw, "## %s: %s (%d)\n\nScanned %s.", r.Kind, mdText(r.Target), len(r.Findings), r.StartedAt.UTC().Format(timeLayout))
		if r.Parent != nil {
			fmt.Fprintf(bw, " Found by the scan of %s.", mdText(r.Parent.Kind+" "+r.Parent.Target))
		}
		if r.Proxied {
			fmt.Fprint(bw, " Run through a proxy.")
		}
		fmt.Fprint(bw, "\n\n")
		for _, t := range r.Tools {
			line := fmt.Sprintf("- **%s**: %s, %d found, %s", t.Tool, t.Status, t.Findings, (time.Duration(t.DurationMS) * time.Millisecond).Round(time.Second))
			for _, extra := range []string{t.Note, t.Error} {
				if extra != "" {
					line += ". " + mdText(extra)
				}
			}
			fmt.Fprintln(bw, line)
		}
		fmt.Fprintln(bw)
		if len(r.Findings) == 0 {
			fmt.Fprint(bw, "No findings.\n\n")
			continue
		}
		byType := map[string][]scan.Finding{}
		for _, f := range r.Findings {
			byType[f.Type] = append(byType[f.Type], f)
		}
		for _, typ := range scan.Types {
			list := byType[typ]
			if len(list) == 0 {
				continue
			}
			named := false
			for _, f := range list {
				named = named || f.Name != ""
			}
			headers := []string{"Value", "Found by", "Details"}
			if named {
				headers = append([]string{"Name"}, headers...)
			}
			var rows [][]string
			for _, f := range list {
				row := []string{mdValue(f.Value), mdText(strings.Join(f.Sources, ", ")), mdText(detailText(f))}
				if named {
					row = append([]string{mdText(f.Name)}, row...)
				}
				rows = append(rows, row)
			}
			fmt.Fprintf(bw, "### %s (%d)\n\n", scan.Title(typ), len(list))
			mdTable(bw, headers, rows)
		}
	}
	return bw.err
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// errWriter remembers the first failed write, so a document can be written
// without checking every line.
type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) Write(p []byte) (int, error) {
	if e.err != nil {
		return len(p), nil
	}
	n, err := e.w.Write(p)
	e.err = err
	return n, nil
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
h2.plain { border-top:0; padding-top:0; margin-top:28px; }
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
{{if gt (len .Scans) 1}}
<h2 class="plain">Summary</h2>
<div class="scroll"><table>
<thead><tr><th>Target</th><th>Kind</th><th>Scanned</th><th>Findings</th><th>Tools</th><th>Found by the scan of</th></tr></thead>
<tbody>
{{range .Scans}}<tr><td class="v"><a href="#{{.ID}}">{{.Target}}</a></td><td>{{.Kind}}</td><td>{{.When}}</td><td>{{.Total}}</td><td>{{.ToolsLine}}</td><td class="d">{{.Parent}}</td></tr>
{{end}}</tbody>
</table></div>
{{if .Links}}
<h3>Found for more than one target <span class="count">({{len .Links}})</span></h3>
<div class="scroll"><table>
<thead><tr><th>Type</th><th>Finding</th><th>Targets</th></tr></thead>
<tbody>
{{range .Links}}<tr><td>{{.Type}}</td><td class="v">{{.Finding}}</td><td class="d">{{range $i, $t := .Targets}}{{if $i}}, {{end}}{{$t}}{{end}}</td></tr>
{{end}}</tbody>
</table></div>
{{end}}
{{end}}
{{range .Scans}}
<h2 id="{{.ID}}">{{.Kind}}: {{.Target}} <span class="count">({{.Total}})</span></h2>
<p class="muted">Scanned {{.When}}{{if .Parent}}. Found by the scan of {{.Parent}}{{end}}{{if .Proxied}}. Run through a proxy{{end}}</p>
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

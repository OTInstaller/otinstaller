package export

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otinstaller/otinstaller/internal/scan"
)

// investigation is a domain, a second domain on the same address, and the
// scan of that address, which the first scan led to.
func investigation() []*scan.Report {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ok := []scan.ToolResult{{Tool: "dnsx", Status: scan.OK, Findings: 2, DurationMS: 2000}}
	return []*scan.Report{
		{Kind: scan.Domain, Target: "example.com", StartedAt: at, Tools: ok, Findings: []scan.Finding{
			{Type: scan.Fact, Name: "DNSSEC", Value: "enabled", Sources: []string{"checkdmarc"}},
			{Type: scan.DNSRecord, Name: "A", Value: "203.0.113.7", Sources: []string{"dnsx"}},
			{Type: scan.DNSRecord, Name: "NS", Value: "ns1.example.net", Sources: []string{"dnsx"}},
		}},
		{Kind: scan.Domain, Target: "example.org", StartedAt: at.Add(time.Minute), Findings: []scan.Finding{
			{Type: scan.Fact, Name: "DNSSEC", Value: "enabled", Sources: []string{"checkdmarc"}},
			{Type: scan.DNSRecord, Name: "A", Value: "203.0.113.7", Sources: []string{"dnsx"}},
			{Type: scan.DNSRecord, Name: "NS", Value: "ns1.example.org", Sources: []string{"dnsx"}},
		}, Tools: []scan.ToolResult{{Tool: "dnsx", Status: scan.OK}, {Tool: "subfinder", Status: scan.Failed, Error: "exit status 1"}}},
		{Kind: scan.IPAddress, Target: "203.0.113.7", StartedAt: at.Add(2 * time.Minute), Tools: ok,
			Parent: &scan.Ref{Kind: scan.Domain, Target: "example.com"}},
	}
}

func TestLinksAcrossTargets(t *testing.T) {
	got := links(investigation())
	if len(got) != 1 {
		t.Fatalf("links = %+v; want the shared address alone", got)
	}
	l := got[0]
	if l.Type != "DNS records" || l.Finding != "A 203.0.113.7" || strings.Join(l.Targets, "|") != "domain example.com|domain example.org" {
		t.Errorf("link = %+v", l)
	}
	// One target scanned twice shares nothing with itself.
	twice := []*scan.Report{investigation()[0], investigation()[0]}
	if got := links(twice); len(got) != 0 {
		t.Errorf("links within one target = %+v", got)
	}
}

func TestHTMLSummarisesSeveralScans(t *testing.T) {
	var b bytes.Buffer
	if err := HTML(&b, "Case: acme", investigation()); err != nil {
		t.Fatal(err)
	}
	page := b.String()
	for _, want := range []string{
		"Summary", `<a href="#scan-2">example.org</a>`, `<h2 id="scan-2">`,
		"1 of 2 ran, 1 did not finish", "Found for more than one target", "A 203.0.113.7",
		"Found by the scan of domain example.com",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	// A single scan needs no summary of itself.
	b.Reset()
	HTML(&b, "one", investigation()[:1])
	if strings.Contains(b.String(), "Summary") {
		t.Error("a report of one scan should have no summary")
	}
}

func TestMarkdown(t *testing.T) {
	var b bytes.Buffer
	if err := Markdown(&b, "Case: acme", investigation()); err != nil {
		t.Fatal(err)
	}
	doc := b.String()
	for _, want := range []string{
		"# Case: acme\n", "3 scans, 6 findings.", "## Summary\n",
		"| example.org | domain | 1 Dec 2026 10:01 UTC | 3 | 1 of 2 ran, 1 did not finish |  |",
		"### Found for more than one target\n", "| DNS records | A 203.0.113.7 | domain example.com, domain example.org |",
		"## ip: 203.0.113.7 (0)\n\nScanned 1 Dec 2026 10:02 UTC. Found by the scan of domain example.com.",
		"- **subfinder**: failed, 0 found, 0s. exit status 1\n",
		"### DNS records (2)\n\n| Name | Value | Found by | Details |\n| --- | --- | --- | --- |\n| A | 203.0.113.7 | dnsx |  |",
		"No findings.",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("document is missing %q", want)
		}
	}
}

// A finding is text from the internet. It must not be able to add a link,
// an image, a heading or a table cell to the document it is quoted in.
func TestMarkdownEscapesFindings(t *testing.T) {
	var b bytes.Buffer
	if err := Markdown(&b, "t", []*scan.Report{report()}); err != nil {
		t.Fatal(err)
	}
	doc := b.String()
	for _, banned := range []string{"<script>", "](http", "(javascript:", "=HYPERLINK(\"http://evil\") |\n|"} {
		if strings.Contains(doc, banned) {
			t.Errorf("document holds %q unescaped", banned)
		}
	}
	if !strings.Contains(doc, "<https://github.com/johndoe>") {
		t.Error("an https value should be a link")
	}
	if !strings.Contains(doc, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("the hostile name should be kept, escaped")
	}

	cell := mdText("a | b\n[x](http://evil) ![i](http://evil/p.png) `code` *bold* # h")
	if strings.Contains(cell, "\n") || strings.Contains(cell, " | ") || strings.Contains(cell, "[x]") || strings.Contains(cell, "![") {
		t.Errorf("mdText = %q", cell)
	}
	// A web address with anything odd in it stays text.
	if got := mdValue("https://example.com/a b"); strings.HasPrefix(got, "<") {
		t.Errorf("mdValue made a link of %q", got)
	}
}

func TestWritePicksMarkdown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.MD")
	if err := Write(path, "Notes", investigation()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(data), "# Notes\n") {
		t.Errorf("wrote %q, %v", string(data[:min(len(data), 20)]), err)
	}
}

func TestJSONListIsAlwaysAnArray(t *testing.T) {
	for _, reports := range [][]*scan.Report{nil, investigation()[:1], investigation()} {
		var b bytes.Buffer
		if err := JSONList(&b, reports); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(b.String(), "[") {
			t.Errorf("%d report(s) were written as %q", len(reports), b.String()[:1])
		}
	}
}

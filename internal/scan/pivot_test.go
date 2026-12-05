package scan

import (
	"strings"
	"testing"
)

func refs(list []Ref) string {
	var out []string
	for _, r := range list {
		out = append(out, r.Kind+"="+r.Target)
	}
	return strings.Join(out, " ")
}

func TestPivots(t *testing.T) {
	rep := &Report{Kind: Domain, Target: "example.com", Findings: []Finding{
		{Type: Subdomain, Value: "www.example.com"},
		{Type: Hostname, Value: "Example.NET"},
		{Type: Hostname, Value: "example.com"}, // the target itself
		{Type: DNSRecord, Name: "A", Value: "203.0.113.7"},
		{Type: DNSRecord, Name: "AAAA", Value: "2001:db8::1"},
		{Type: DNSRecord, Name: "TXT", Value: "v=spf1 -all"},
		{Type: DNSRecord, Name: "A", Value: "10.0.0.5"}, // private: nothing to look up
		{Type: IP, Value: "203.0.113.7"},                // the A record again
		{Type: IP, Value: "not an address"},
		{Type: EmailAddr, Value: "Info@Example.com"},
		{Type: Fact, Name: "SPF", Value: "none"},
	}}
	// Email addresses first, then addresses, then host names. Subdomains
	// are not followed.
	want := "email=Info@Example.com ip=203.0.113.7 ip=2001:db8::1 domain=example.net"
	if got := refs(Pivots(rep)); got != want {
		t.Errorf("Pivots = %s\n   want  %s", got, want)
	}

	// An IP address leads to host names, never back to an address.
	ip := &Report{Kind: IPAddress, Target: "203.0.113.7", Findings: []Finding{
		{Type: Hostname, Value: "host.example.com"},
		{Type: IP, Value: "203.0.113.8"},
	}}
	if got := refs(Pivots(ip)); got != "domain=host.example.com" {
		t.Errorf("Pivots of an IP address = %s", got)
	}

	// Nothing a username or an email scan finds is a target.
	user := &Report{Kind: Username, Target: "johndoe", Findings: []Finding{{Type: Account, Name: "GitHub", Value: "https://github.com/johndoe"}}}
	if got := Pivots(user); len(got) != 0 {
		t.Errorf("Pivots of a username = %v", got)
	}
}

// Whatever a pivot leads to is scanned with its kind's default tools, so
// following findings must never start a tool that connects to a target.
func TestPivotsNeverLeadToAURL(t *testing.T) {
	for _, kind := range Kinds {
		for _, next := range PivotKinds(kind) {
			if next == URL {
				t.Errorf("a %s scan can pivot to a URL, whose default tools connect to it", kind)
			}
		}
	}
}

func TestDiff(t *testing.T) {
	older := &Report{
		Tools: []ToolResult{{Tool: "subfinder", Status: OK}, {Tool: "theharvester", Status: OK}, {Tool: "checkdmarc", Status: OK}},
		Findings: []Finding{
			{Type: Subdomain, Value: "www.example.com", Sources: []string{"subfinder", "theharvester"}},
			{Type: Subdomain, Value: "old.example.com", Sources: []string{"subfinder"}},
			{Type: EmailAddr, Value: "info@example.com", Sources: []string{"theharvester"}},
			{Type: Fact, Name: "DMARC policy", Value: "none", Sources: []string{"checkdmarc"}},
			{Type: SearchLink, Name: "Social media", Value: "https://www.google.com/search?q=a", Sources: []string{"phoneinfoga"}},
		},
	}
	newer := &Report{
		// theharvester failed this time, so it cannot say the address is gone.
		Tools: []ToolResult{{Tool: "subfinder", Status: OK}, {Tool: "theharvester", Status: Failed}, {Tool: "checkdmarc", Status: OK}},
		Findings: []Finding{
			{Type: Subdomain, Value: "WWW.example.com", Sources: []string{"subfinder"}},
			{Type: Subdomain, Value: "new.example.com", Sources: []string{"subfinder"}},
			{Type: Fact, Name: "DMARC policy", Value: "reject", Sources: []string{"checkdmarc"}},
			{Type: SearchLink, Name: "Social media", Value: "https://www.google.com/search?q=b", Sources: []string{"phoneinfoga"}},
		},
	}
	show := func(list []Finding) string {
		var out []string
		for _, f := range list {
			out = append(out, strings.TrimSpace(f.Name+" "+f.Value))
		}
		return strings.Join(out, "|")
	}
	c := Diff(older, newer)
	if got := show(c.Added); got != "new.example.com|DMARC policy reject" {
		t.Errorf("added = %s", got)
	}
	// A changed value shows as the old one gone and the new one added.
	if got := show(c.Removed); got != "old.example.com|DMARC policy none" {
		t.Errorf("removed = %s", got)
	}
	if got := show(c.Unchecked); got != "info@example.com" {
		t.Errorf("unchecked = %s; a finding whose only tool failed is neither kept nor gone", got)
	}
	if c.Empty() {
		t.Error("Empty() = true for a change with findings in it")
	}
	if same := Diff(older, older); !same.Empty() || same.Added == nil {
		t.Errorf("a scan compared with itself = %+v; want empty lists, not null ones", same)
	}
}

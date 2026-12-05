package scan

import (
	"net/netip"
	"strings"
)

// Ref names a scan by what it scanned.
type Ref struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
}

// pivotKinds says what scanning each kind of target can turn up that is
// worth a scan of its own.
var pivotKinds = map[string][]string{
	Domain:    {Email, IPAddress, Domain},
	IPAddress: {Domain},
	URL:       {IPAddress, Domain},
}

// PivotKinds returns the kinds of target a scan of kind can lead to.
func PivotKinds(kind string) []string { return pivotKinds[kind] }

// Pivots returns the findings of a report that can be scanned in their own
// right: email addresses first, then IP addresses, then related host names.
//
// Subdomains are left out on purpose. A domain can have hundreds, and a
// scan of each mostly repeats its parent's.
func Pivots(rep *Report) []Ref {
	allowed := pivotKinds[rep.Kind]
	var emails, ips, hosts []Ref
	seen := map[Ref]bool{{rep.Kind, rep.Target}: true}
	add := func(list *[]Ref, kind, value string) {
		if !contains(allowed, kind) {
			return
		}
		target, err := Normalize(kind, value)
		if err != nil {
			return
		}
		if r := (Ref{kind, target}); !seen[r] {
			seen[r] = true
			*list = append(*list, r)
		}
	}
	for _, f := range rep.Findings {
		switch {
		case f.Type == EmailAddr:
			add(&emails, Email, f.Value)
		case f.Type == IP, f.Type == DNSRecord && (f.Name == "A" || f.Name == "AAAA"):
			if public(f.Value) {
				add(&ips, IPAddress, f.Value)
			}
		case f.Type == Hostname:
			add(&hosts, Domain, f.Value)
		}
	}
	return append(append(emails, ips...), hosts...)
}

// public reports whether s is an address on the open internet. A private
// or reserved one says nothing to the tools that look addresses up.
func public(s string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil {
		return false
	}
	return !addr.IsPrivate() && !addr.IsLoopback() && !addr.IsUnspecified() && !addr.IsLinkLocalUnicast() && !addr.IsMulticast()
}

// Change is what differs between two scans of one target.
type Change struct {
	Added   []Finding `json:"added"`
	Removed []Finding `json:"removed"`
	// Unchecked are findings of the older scan that the newer one neither
	// confirms nor rules out: every tool that had reported them failed, was
	// cut short, or was not run.
	Unchecked []Finding `json:"unchecked"`
}

// Empty reports whether the two scans found the same things.
func (c Change) Empty() bool { return len(c.Added)+len(c.Removed)+len(c.Unchecked) == 0 }

// Diff compares two scans of the same target. Prepared web searches are
// not compared: they are built from the target, not found.
func Diff(older, newer *Report) Change {
	// Only a tool that ran to the end can say a finding is gone.
	ran := map[string]bool{}
	for _, t := range newer.Tools {
		if t.Status == OK {
			ran[t.Tool] = true
		}
	}
	index := func(rep *Report) map[string]bool {
		m := map[string]bool{}
		for _, f := range rep.Findings {
			m[key(f)] = true
		}
		return m
	}
	before, after := index(older), index(newer)

	c := Change{Added: []Finding{}, Removed: []Finding{}, Unchecked: []Finding{}}
	for _, f := range newer.Findings {
		if f.Type != SearchLink && !before[key(f)] {
			c.Added = append(c.Added, f)
		}
	}
	for _, f := range older.Findings {
		if f.Type == SearchLink || after[key(f)] {
			continue
		}
		checked := false
		for _, s := range f.Sources {
			checked = checked || ran[s]
		}
		if checked {
			c.Removed = append(c.Removed, f)
		} else {
			c.Unchecked = append(c.Unchecked, f)
		}
	}
	return c
}

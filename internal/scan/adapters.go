package scan

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Adapter teaches ot how to drive one tool for a scan: which arguments
// make it report in a parseable form, and how to read what it reports.
type Adapter struct {
	Tool  string
	Kinds []string
	// Default adapters run when the user does not pick tools. The others
	// are slow or noisy and have to be asked for with --tools.
	Default bool
	// NeedsDir marks tools that deliver results as files in the working
	// directory, which does not work through a Docker install.
	NeedsDir bool
	Args     func(kind, target, dir string) []string
	// Parse returns the findings and an optional note about the run's
	// quality (rate limits, sites that could not be checked).
	Parse func(kind, target, dir string, stdout []byte) (findings []Finding, note string, err error)
}

// Supports reports whether the adapter handles a target kind.
func (a *Adapter) Supports(kind string) bool { return contains(a.Kinds, kind) }

// harvesterSources are theHarvester sources that work without an API key.
const harvesterSources = "crtsh,hackertarget,rapiddns,otx,certspotter,urlscan,duckduckgo,subdomaincenter"

// Adapters lists every tool `ot scan` can drive.
var Adapters = []*Adapter{
	{
		Tool: "sherlock", Kinds: []string{Username}, Default: true, NeedsDir: true,
		Args: func(_, target, _ string) []string {
			return []string{target, "--csv", "--no-color", "--print-found", "--timeout", "15"}
		},
		Parse: func(_, _, dir string, _ []byte) ([]Finding, string, error) {
			data, err := readOne(dir, "*.csv")
			if err != nil {
				return nil, "", err
			}
			return parseSherlock(data)
		},
	},
	{
		Tool: "maigret", Kinds: []string{Username}, Default: true, NeedsDir: true,
		Args: func(_, target, dir string) []string {
			// --no-recursion: scan the given username only, not the other
			// usernames maigret finds on the way.
			return []string{target, "-J", "simple", "--folderoutput", dir, "--no-recursion", "--no-color", "--no-progressbar", "--timeout", "15"}
		},
		Parse: func(_, _, dir string, _ []byte) ([]Finding, string, error) {
			data, err := readOne(dir, "report_*_simple.json")
			if err != nil {
				return nil, "", err
			}
			return parseMaigret(data)
		},
	},
	{
		Tool: "socialscan", Kinds: []string{Username, Email}, Default: true, NeedsDir: true,
		Args: func(_, target, dir string) []string {
			return []string{target, "--json", filepath.Join(dir, "socialscan.json")}
		},
		Parse: func(kind, _, dir string, _ []byte) ([]Finding, string, error) {
			data, err := readOne(dir, "socialscan.json")
			if err != nil {
				return nil, "", err
			}
			return parseSocialscan(kind, data)
		},
	},
	{
		Tool: "holehe", Kinds: []string{Email}, Default: true, NeedsDir: true,
		Args: func(_, target, _ string) []string {
			return []string{target, "--only-used", "--no-color", "--no-clear", "-C"}
		},
		Parse: func(_, _, dir string, _ []byte) ([]Finding, string, error) {
			data, err := readOne(dir, "holehe_*_results.csv")
			if err != nil {
				return nil, "", err
			}
			return parseHolehe(data)
		},
	},
	{
		Tool: "subfinder", Kinds: []string{Domain}, Default: true,
		Args: func(_, target, _ string) []string {
			return []string{"-d", target, "-silent", "-oJ"}
		},
		Parse: func(_, _, _ string, stdout []byte) ([]Finding, string, error) {
			return parseSubfinder(stdout)
		},
	},
	{
		Tool: "theharvester", Kinds: []string{Domain}, Default: true, NeedsDir: true,
		Args: func(_, target, dir string) []string {
			return []string{"-d", target, "-b", harvesterSources, "-f", filepath.Join(dir, "harvester"), "-q"}
		},
		Parse: func(_, _, dir string, _ []byte) ([]Finding, string, error) {
			data, err := readOne(dir, "harvester.json")
			if err != nil {
				return nil, "", err
			}
			return parseHarvester(data)
		},
	},
	{
		// Resolving thousands of permutations takes minutes, so dnstwist is
		// opt-in.
		Tool: "dnstwist", Kinds: []string{Domain},
		Args: func(_, target, _ string) []string {
			return []string{"--registered", "--format", "json", target}
		},
		Parse: func(_, _, _ string, stdout []byte) ([]Finding, string, error) {
			return parseDnstwist(stdout)
		},
	},
	{
		Tool: "phoneinfoga", Kinds: []string{Phone}, Default: true,
		Args: func(_, target, _ string) []string {
			return []string{"scan", "-n", target}
		},
		Parse: func(_, _, _ string, stdout []byte) ([]Finding, string, error) {
			return parsePhoneinfoga(stdout)
		},
	},
}

// For returns the adapters for a target kind: the default set, or the
// named tools.
func For(kind string, tools []string) ([]*Adapter, error) {
	var out []*Adapter
	if len(tools) == 0 {
		for _, a := range Adapters {
			if a.Default && a.Supports(kind) {
				out = append(out, a)
			}
		}
		return out, nil
	}
	var capable []string
	for _, a := range Adapters {
		if a.Supports(kind) {
			capable = append(capable, a.Tool)
		}
	}
	seen := map[string]bool{}
	for _, name := range tools {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		var found *Adapter
		for _, a := range Adapters {
			if a.Tool == name && a.Supports(kind) {
				found = a
			}
		}
		if found == nil {
			return nil, fmt.Errorf("%s cannot scan a %s; tools that can: %s", name, kind, strings.Join(capable, ", "))
		}
		out = append(out, found)
	}
	return out, nil
}

// readOne reads the single file in dir matching pattern.
func readOne(dir, pattern string) ([]byte, error) {
	matches, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no %s file was written; the tool's output format may have changed", pattern)
	}
	return os.ReadFile(matches[0])
}

// csvRows reads a CSV with a header row and returns each row as a map.
func csvRows(data []byte, required ...string) ([]map[string]string, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	records, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, errors.New("the results file is empty")
	}
	header := records[0]
	for _, col := range required {
		if !contains(header, col) {
			return nil, fmt.Errorf("the results have no %q column; the tool's output format may have changed", col)
		}
	}
	var rows []map[string]string
	for _, rec := range records[1:] {
		row := map[string]string{}
		for i, v := range rec {
			if i < len(header) {
				row[header[i]] = v
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func parseSherlock(data []byte) ([]Finding, string, error) {
	rows, err := csvRows(data, "name", "url_user", "exists")
	if err != nil {
		return nil, "", err
	}
	var out []Finding
	for _, r := range rows {
		if r["exists"] == "Claimed" && r["url_user"] != "" {
			out = append(out, Finding{Type: Account, Name: r["name"], Value: r["url_user"]})
		}
	}
	return out, "", nil
}

func parseMaigret(data []byte) ([]Finding, string, error) {
	var sites map[string]json.RawMessage
	if err := json.Unmarshal(data, &sites); err != nil {
		return nil, "", err
	}
	var out []Finding
	for name, raw := range sites {
		var s struct {
			URLUser string `json:"url_user"`
			Status  struct {
				Status string         `json:"status"`
				IDs    map[string]any `json:"ids"`
				Tags   []string       `json:"tags"`
			} `json:"status"`
		}
		if json.Unmarshal(raw, &s) != nil || s.Status.Status != "Claimed" || s.URLUser == "" {
			continue
		}
		f := Finding{Type: Account, Name: name, Value: s.URLUser, Details: map[string]string{}}
		// ids holds what maigret read off the profile page: name, location,
		// follower counts and so on.
		for k, v := range s.Status.IDs {
			if str, ok := v.(string); ok && str != "" && !strings.HasPrefix(k, "_") && k != "image" {
				f.Details[k] = str
			}
		}
		if len(s.Status.Tags) > 0 {
			f.Details["tags"] = strings.Join(s.Status.Tags, ", ")
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, "", nil
}

func parseSocialscan(kind string, data []byte) ([]Finding, string, error) {
	var doc map[string][]struct {
		Platform  string `json:"platform"`
		Available string `json:"available"`
		Valid     string `json:"valid"`
		Success   string `json:"success"`
		Link      string `json:"link"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, "", err
	}
	var out []Finding
	total, unchecked := 0, 0
	for _, results := range doc {
		for _, r := range results {
			total++
			if !strings.EqualFold(r.Success, "true") {
				unchecked++
				continue
			}
			// "Not available" on a valid query means someone holds it.
			if !strings.EqualFold(r.Valid, "true") || !strings.EqualFold(r.Available, "false") {
				continue
			}
			switch {
			case kind == Email:
				out = append(out, Finding{Type: Registration, Name: r.Platform, Value: strings.ToLower(r.Platform)})
			case r.Link != "":
				out = append(out, Finding{Type: Account, Name: r.Platform, Value: r.Link})
			}
		}
	}
	note := ""
	if unchecked > 0 {
		note = fmt.Sprintf("%d of %d platforms could not be checked", unchecked, total)
	}
	return out, note, nil
}

func parseHolehe(data []byte) ([]Finding, string, error) {
	rows, err := csvRows(data, "name", "domain", "exists", "rateLimit")
	if err != nil {
		return nil, "", err
	}
	var out []Finding
	limited := 0
	for _, r := range rows {
		if r["rateLimit"] == "True" {
			limited++
		}
		if r["exists"] != "True" {
			continue
		}
		f := Finding{Type: Registration, Name: r["name"], Value: r["domain"], Details: map[string]string{}}
		for col, label := range map[string]string{"emailrecovery": "recovery_email", "phoneNumber": "recovery_phone", "others": "other"} {
			if v := r[col]; v != "" && v != "None" {
				f.Details[label] = v
			}
		}
		out = append(out, f)
	}
	note := ""
	if limited > 0 {
		note = fmt.Sprintf("%d of %d sites rate-limited the check", limited, len(rows))
	}
	return out, note, nil
}

func parseSubfinder(stdout []byte) ([]Finding, string, error) {
	sources := map[string][]string{}
	var hosts []string
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	bad := 0
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec struct {
			Host   string `json:"host"`
			Source string `json:"source"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.Host == "" {
			bad++
			continue
		}
		host := strings.ToLower(rec.Host)
		if _, ok := sources[host]; !ok {
			hosts = append(hosts, host)
		}
		if rec.Source != "" && !contains(sources[host], rec.Source) {
			sources[host] = append(sources[host], rec.Source)
		}
	}
	if len(hosts) == 0 && bad > 0 {
		return nil, "", errors.New("the output was not JSON lines; the tool's output format may have changed")
	}
	var out []Finding
	for _, h := range hosts {
		f := Finding{Type: Subdomain, Value: h}
		if len(sources[h]) > 0 {
			sort.Strings(sources[h])
			f.Details = map[string]string{"via": strings.Join(sources[h], ", ")}
		}
		out = append(out, f)
	}
	return out, "", nil
}

func parseHarvester(data []byte) ([]Finding, string, error) {
	var doc struct {
		Hosts  []string `json:"hosts"`
		Emails []string `json:"emails"`
		IPs    []string `json:"ips"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, "", err
	}
	var out []Finding
	ips := map[string][]string{}
	var hosts []string
	for _, h := range doc.Hosts {
		// Entries are "host" or "host:ip"; an IPv6 address has colons of
		// its own, so split at the first one only.
		host, ip, _ := strings.Cut(h, ":")
		host = strings.ToLower(strings.TrimSpace(host))
		if host == "" || strings.HasPrefix(host, "*") {
			continue
		}
		if _, ok := ips[host]; !ok {
			hosts = append(hosts, host)
			ips[host] = nil
		}
		if ip != "" && !contains(ips[host], ip) {
			ips[host] = append(ips[host], ip)
		}
	}
	for _, h := range hosts {
		f := Finding{Type: Subdomain, Value: h}
		if len(ips[h]) > 0 {
			f.Details = map[string]string{"ip": strings.Join(ips[h], ", ")}
		}
		out = append(out, f)
	}
	for _, e := range doc.Emails {
		out = append(out, Finding{Type: EmailAddr, Value: strings.ToLower(e)})
	}
	for _, ip := range doc.IPs {
		out = append(out, Finding{Type: IP, Value: ip})
	}
	return out, "", nil
}

func parseDnstwist(stdout []byte) ([]Finding, string, error) {
	var doc []struct {
		Domain string   `json:"domain"`
		Fuzzer string   `json:"fuzzer"`
		A      []string `json:"dns_a"`
		MX     []string `json:"dns_mx"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &doc); err != nil {
		return nil, "", err
	}
	var out []Finding
	for _, d := range doc {
		if d.Domain == "" || strings.HasPrefix(d.Fuzzer, "*") { // "*original" is the target itself
			continue
		}
		f := Finding{Type: Lookalike, Value: d.Domain, Details: map[string]string{"technique": d.Fuzzer}}
		if a := joinNonEmpty(d.A); a != "" {
			f.Details["ip"] = a
		}
		if mx := joinNonEmpty(d.MX); mx != "" {
			f.Details["mail"] = mx
		}
		out = append(out, f)
	}
	return out, "", nil
}

func joinNonEmpty(list []string) string {
	var kept []string
	for _, v := range list {
		if v != "" {
			kept = append(kept, v)
		}
	}
	return strings.Join(kept, ", ")
}

// parsePhoneinfoga reads phoneinfoga's text report: a "Results for
// <scanner>" heading per scanner, then either "Field: value" lines or
// groups of search URLs under a "Group:" heading.
func parsePhoneinfoga(stdout []byte) ([]Finding, string, error) {
	var out []Finding
	var scanner, group string
	sawResults := false
	for _, raw := range strings.Split(string(stdout), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if s, ok := strings.CutPrefix(line, "Results for "); ok {
			scanner, group, sawResults = s, "", true
			continue
		}
		if scanner == "" {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch {
		case v == "":
			group = k
		case k == "URL":
			out = append(out, Finding{Type: SearchLink, Name: group, Value: v})
		default:
			out = append(out, Finding{Type: PhoneInfo, Name: k, Value: v, Details: map[string]string{"scanner": scanner}})
		}
	}
	if !sawResults {
		return nil, "", errors.New("no \"Results for\" section in the output")
	}
	return out, "", nil
}

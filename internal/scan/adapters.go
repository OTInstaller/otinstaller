package scan

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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
	// ExitsNonZero marks a tool that ends with a non-zero status even when
	// all went well, so that only its results say whether it worked.
	ExitsNonZero bool
	Args         func(kind, target, dir string) []string
	// Stdin, if set, is the text fed to the tool's standard input, for a
	// tool that reads its targets there.
	Stdin func(kind, target string) string
	// Parse returns the findings and an optional note about the run's
	// quality (rate limits, sites that could not be checked).
	Parse func(kind, target, dir string, stdout []byte) (findings []Finding, note string, err error)
}

// Supports reports whether the adapter handles a target kind.
func (a *Adapter) Supports(kind string) bool { return contains(a.Kinds, kind) }

// harvesterSources are theHarvester sources that work without an API key.
const harvesterSources = "crtsh,hackertarget,rapiddns,otx,certspotter,urlscan,duckduckgo,subdomaincenter"

// Adapters lists every tool `ot scan` can drive. A tool that is a default
// for one kind of target and opt-in for another has an entry for each.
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
		// holehe ends with exit("All results have been exported"), which is
		// status 1, each time it has written its results.
		Tool: "holehe", Kinds: []string{Email}, Default: true, NeedsDir: true, ExitsNonZero: true,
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
	{
		// dnsx reads its targets from standard input: its -d flag is for
		// brute-forcing names under a domain.
		Tool: "dnsx", Kinds: []string{Domain, IPAddress}, Default: true,
		Args: func(kind, _, _ string) []string {
			if kind == IPAddress {
				return []string{"-ptr", "-resp", "-json", "-silent"}
			}
			return []string{"-a", "-aaaa", "-cname", "-mx", "-ns", "-txt", "-resp", "-json", "-silent"}
		},
		Stdin: func(_, target string) string { return target + "\n" },
		Parse: func(kind, _, _ string, stdout []byte) ([]Finding, string, error) {
			return parseDnsx(kind, stdout)
		},
	},
	{
		Tool: "checkdmarc", Kinds: []string{Domain}, Default: true,
		Args: func(_, target, _ string) []string { return []string{target} },
		Parse: func(_, _, _ string, stdout []byte) ([]Finding, string, error) {
			return parseCheckdmarc(stdout)
		},
	},
	{
		Tool: "ipinfo", Kinds: []string{IPAddress}, Default: true,
		Args: func(_, target, _ string) []string { return []string{target, "--json"} },
		Parse: func(_, _, _ string, stdout []byte) ([]Finding, string, error) {
			return parseIPinfo(stdout)
		},
	},
	{
		Tool: "cdncheck", Kinds: []string{IPAddress}, Default: true,
		Args: func(_, target, _ string) []string { return []string{"-i", target, "-resp", "-jsonl", "-silent"} },
		Parse: func(_, _, _ string, stdout []byte) ([]Finding, string, error) {
			return parseCdncheck(stdout)
		},
	},
	// httpx and tlsx connect to the target, so they run by default only
	// for a URL, where connecting is the point of the scan.
	{Tool: "httpx", Kinds: []string{URL}, Default: true, Args: httpxArgs, Parse: parseHttpx},
	{Tool: "httpx", Kinds: []string{Domain, IPAddress}, Args: httpxArgs, Parse: parseHttpx},
	{Tool: "tlsx", Kinds: []string{URL}, Default: true, Args: tlsxArgs, Parse: parseTlsx},
	{Tool: "tlsx", Kinds: []string{Domain, IPAddress}, Args: tlsxArgs, Parse: parseTlsx},
	{
		// wafw00f provokes the firewall with requests that look like
		// attacks, so it is never a default.
		Tool: "wafw00f", Kinds: []string{URL},
		Args: func(_, target, _ string) []string { return []string{target, "-f", "json", "-o", "-"} },
		Parse: func(_, _, _ string, stdout []byte) ([]Finding, string, error) {
			return parseWafw00f(stdout)
		},
	},
}

// Tools returns the names of the tools that can scan a kind, split into
// the ones that run by default and the ones that have to be asked for.
func Tools(kind string) (defaults, optional []string) {
	for _, a := range Adapters {
		switch {
		case !a.Supports(kind):
		case a.Default:
			defaults = append(defaults, a.Tool)
		default:
			optional = append(optional, a.Tool)
		}
	}
	return defaults, optional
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
			return nil, fmt.Errorf("%s cannot scan %s; tools that can: %s", name, Noun(kind), strings.Join(capable, ", "))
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
			// The platform is the finding. A result without one is not a
			// result this parser knows.
			if strings.TrimSpace(r.Platform) == "" {
				return nil, "", errors.New("a result names no platform; the tool's output format may have changed")
			}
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
	// A blank entry is skipped here as it is among the hosts.
	for _, e := range doc.Emails {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			out = append(out, Finding{Type: EmailAddr, Value: e})
		}
	}
	for _, ip := range doc.IPs {
		if ip = strings.TrimSpace(ip); ip != "" {
			out = append(out, Finding{Type: IP, Value: ip})
		}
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

// jsonLines decodes output holding one JSON object per line, keeping the
// objects valid accepts. Output with lines but no such object is a change
// of format, not an empty result.
func jsonLines[T any](out []byte, valid func(*T) bool) ([]T, error) {
	var recs []T
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	bad := 0
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec T
		if json.Unmarshal(line, &rec) != nil || !valid(&rec) {
			bad++
			continue
		}
		recs = append(recs, rec)
	}
	if len(recs) == 0 && bad > 0 {
		return nil, errors.New("the output was not JSON lines; the tool's output format may have changed")
	}
	return recs, nil
}

func fact(name, value string) Finding { return Finding{Type: Fact, Name: name, Value: value} }

// hostName tidies a host name out of a DNS answer or a certificate.
func hostName(s string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "."))
}

func parseDnsx(kind string, stdout []byte) ([]Finding, string, error) {
	type rec struct {
		Host  string   `json:"host"`
		A     []string `json:"a"`
		AAAA  []string `json:"aaaa"`
		CNAME []string `json:"cname"`
		MX    []string `json:"mx"`
		NS    []string `json:"ns"`
		TXT   []string `json:"txt"`
		PTR   []string `json:"ptr"`
	}
	recs, err := jsonLines(stdout, func(r *rec) bool { return r.Host != "" })
	if err != nil {
		return nil, "", err
	}
	var out []Finding
	for _, r := range recs {
		if kind == IPAddress {
			for _, h := range r.PTR {
				if h = hostName(h); h != "" {
					out = append(out, Finding{Type: Hostname, Value: h, Details: map[string]string{"from": "reverse DNS"}})
				}
			}
			continue
		}
		for _, set := range []struct {
			typ    string
			values []string
			isHost bool
		}{{"A", r.A, false}, {"AAAA", r.AAAA, false}, {"CNAME", r.CNAME, true}, {"MX", r.MX, true}, {"NS", r.NS, true}, {"TXT", r.TXT, false}} {
			for _, v := range set.values {
				if set.isHost {
					v = hostName(v)
				}
				// A null MX record ("0 .") comes through as an empty name.
				if v = strings.TrimSpace(v); v != "" {
					out = append(out, Finding{Type: DNSRecord, Name: set.typ, Value: v})
				}
			}
		}
	}
	return out, "", nil
}

func parseCheckdmarc(stdout []byte) ([]Finding, string, error) {
	type policy struct {
		Record   *string  `json:"record"`
		Valid    bool     `json:"valid"`
		Error    string   `json:"error"`
		Warnings []string `json:"warnings"`
	}
	var doc struct {
		Domain string `json:"domain"`
		DNSSEC bool   `json:"dnssec"`
		SOA    struct {
			Error string `json:"error"`
		} `json:"soa"`
		NS struct {
			Hostnames []string `json:"hostnames"`
		} `json:"ns"`
		MX struct {
			Hosts []struct {
				Preference int      `json:"preference"`
				Hostname   string   `json:"hostname"`
				Addresses  []string `json:"addresses"`
			} `json:"hosts"`
			Warnings []string `json:"warnings"`
		} `json:"mx"`
		SPF   policy `json:"spf"`
		DMARC struct {
			policy
			Tags struct {
				P struct {
					Value string `json:"value"`
				} `json:"p"`
			} `json:"tags"`
		} `json:"dmarc"`
		MTASTS struct {
			Valid bool `json:"valid"`
		} `json:"mta_sts"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &doc); err != nil {
		return nil, "", err
	}
	if doc.Domain == "" {
		return nil, "", errors.New("the report names no domain; the tool's output format may have changed")
	}
	if strings.Contains(doc.SOA.Error, "does not exist") {
		return nil, doc.SOA.Error, nil
	}
	// A record that is missing matters as much as one that is there: a
	// domain with no SPF or DMARC can be spoofed.
	describe := func(name string, p policy) Finding {
		f := fact(name, "none")
		if p.Record != nil && *p.Record != "" {
			f.Value = *p.Record
		}
		f.Details = map[string]string{}
		if p.Record != nil && !p.Valid && p.Error != "" {
			f.Details["problem"] = p.Error
		}
		if len(p.Warnings) > 0 {
			f.Details["warnings"] = strings.Join(p.Warnings, " ")
		}
		return f
	}
	out := []Finding{describe("SPF", doc.SPF), describe("DMARC", doc.DMARC.policy)}
	if p := doc.DMARC.Tags.P.Value; p != "" {
		out = append(out, fact("DMARC policy", p))
	}
	dnssec := "not enabled"
	if doc.DNSSEC {
		dnssec = "enabled"
	}
	out = append(out, fact("DNSSEC", dnssec))
	if doc.MTASTS.Valid {
		out = append(out, fact("MTA-STS", "enabled"))
	}
	for _, h := range doc.MX.Hosts {
		if name := hostName(h.Hostname); name != "" {
			f := Finding{Type: DNSRecord, Name: "MX", Value: name, Details: map[string]string{"preference": strconv.Itoa(h.Preference)}}
			if ip := joinNonEmpty(h.Addresses); ip != "" {
				f.Details["ip"] = ip
			}
			out = append(out, f)
		}
	}
	for _, h := range doc.NS.Hostnames {
		if name := hostName(h); name != "" {
			out = append(out, Finding{Type: DNSRecord, Name: "NS", Value: name})
		}
	}
	return out, strings.Join(doc.MX.Warnings, " "), nil
}

func parseIPinfo(stdout []byte) ([]Finding, string, error) {
	var doc struct {
		IP          string `json:"ip"`
		Hostname    string `json:"hostname"`
		Bogon       bool   `json:"bogon"`
		Anycast     bool   `json:"anycast"`
		City        string `json:"city"`
		Region      string `json:"region"`
		Country     string `json:"country"`
		CountryName string `json:"country_name"`
		Loc         string `json:"loc"`
		Org         string `json:"org"`
		Timezone    string `json:"timezone"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &doc); err != nil {
		return nil, "", err
	}
	if doc.IP == "" {
		return nil, "", errors.New("the report names no IP address; the tool's output format may have changed")
	}
	if doc.Bogon {
		return []Finding{fact("Address type", "bogon: a private or reserved address, not routed on the internet")}, "", nil
	}
	var out []Finding
	country := doc.CountryName
	if country == "" {
		country = doc.Country
	}
	if place := joinNonEmpty([]string{doc.City, doc.Region, country}); place != "" {
		out = append(out, fact("Location", place))
	}
	for _, kv := range [][2]string{{"Coordinates", doc.Loc}, {"Network", doc.Org}, {"Timezone", doc.Timezone}} {
		if kv[1] != "" {
			out = append(out, fact(kv[0], kv[1]))
		}
	}
	if doc.Anycast {
		out = append(out, fact("Anycast", "yes: served from many places, so the location is one of them"))
	}
	if h := hostName(doc.Hostname); h != "" {
		out = append(out, Finding{Type: Hostname, Value: h, Details: map[string]string{"from": "reverse DNS"}})
	}
	return out, "", nil
}

// edgeLabels name what stands in front of a host, keyed by the type the
// ProjectDiscovery tools report.
var edgeLabels = map[string]string{"cdn": "CDN", "waf": "WAF", "cloud": "Cloud provider"}

func parseCdncheck(stdout []byte) ([]Finding, string, error) {
	type rec struct {
		Input     string `json:"input"`
		CDN       bool   `json:"cdn"`
		CDNName   string `json:"cdn_name"`
		WAF       bool   `json:"waf"`
		WAFName   string `json:"waf_name"`
		Cloud     bool   `json:"cloud"`
		CloudName string `json:"cloud_name"`
	}
	recs, err := jsonLines(stdout, func(r *rec) bool { return r.Input != "" })
	if err != nil {
		return nil, "", err
	}
	var out []Finding
	for _, r := range recs {
		for _, hit := range []struct {
			is   bool
			typ  string
			name string
		}{{r.CDN, "cdn", r.CDNName}, {r.WAF, "waf", r.WAFName}, {r.Cloud, "cloud", r.CloudName}} {
			if hit.is && hit.name != "" {
				out = append(out, fact(edgeLabels[hit.typ], hit.name))
			}
		}
	}
	if len(out) == 0 {
		// cdncheck prints nothing for an address outside its lists.
		return nil, "not in a known CDN, cloud or firewall range", nil
	}
	return out, "", nil
}

func httpxArgs(_, target, _ string) []string {
	return []string{"-u", target, "-json", "-silent", "-probe", "-follow-redirects",
		"-title", "-status-code", "-web-server", "-tech-detect", "-ip", "-cdn"}
}

func parseHttpx(_, target, _ string, stdout []byte) ([]Finding, string, error) {
	type rec struct {
		URL       string   `json:"url"`
		Input     string   `json:"input"`
		FinalURL  string   `json:"final_url"`
		Title     string   `json:"title"`
		Webserver string   `json:"webserver"`
		Status    int      `json:"status_code"`
		Tech      []string `json:"tech"`
		A         []string `json:"a"`
		AAAA      []string `json:"aaaa"`
		CDNName   string   `json:"cdn_name"`
		CDNType   string   `json:"cdn_type"`
		Failed    bool     `json:"failed"`
		Error     string   `json:"error"`
	}
	recs, err := jsonLines(stdout, func(r *rec) bool { return r.Input != "" || r.URL != "" })
	if err != nil {
		return nil, "", err
	}
	var out []Finding
	note := ""
	for _, r := range recs {
		if r.Failed {
			note = "no response"
			// The reason arrives as cause="...".
			if _, cause, ok := strings.Cut(r.Error, `cause="`); ok {
				note += ": " + strings.TrimSuffix(cause, `"`)
			} else if r.Error != "" {
				note += ": " + r.Error
			}
			continue
		}
		if r.URL != "" && strings.TrimSuffix(r.URL, "/") != strings.TrimSuffix(target, "/") {
			out = append(out, fact("Answers at", r.URL))
		}
		if r.FinalURL != "" && r.FinalURL != r.URL {
			out = append(out, fact("Redirects to", r.FinalURL))
		}
		if r.Status != 0 {
			out = append(out, fact("HTTP status", strconv.Itoa(r.Status)))
		}
		if t := strings.Join(strings.Fields(r.Title), " "); t != "" {
			out = append(out, fact("Page title", t))
		}
		if r.Webserver != "" {
			out = append(out, fact("Web server", r.Webserver))
		}
		if label := edgeLabels[r.CDNType]; label != "" && r.CDNName != "" {
			out = append(out, fact(label, r.CDNName))
		}
		for _, t := range r.Tech {
			// A detected version follows the name: "PHP:8.2".
			name, version, _ := strings.Cut(t, ":")
			if name = strings.TrimSpace(name); name == "" {
				continue
			}
			f := Finding{Type: Technology, Value: name}
			if version != "" {
				f.Details = map[string]string{"version": version}
			}
			out = append(out, f)
		}
		for _, ip := range append(append([]string{}, r.A...), r.AAAA...) {
			if ip != "" && ip != target {
				out = append(out, Finding{Type: IP, Value: ip})
			}
		}
	}
	return out, note, nil
}

// targetHost is the host name a scan is about, or "" for an IP address.
func targetHost(kind, target string) string {
	switch kind {
	case Domain:
		return target
	case URL:
		if u, err := url.Parse(target); err == nil {
			return strings.ToLower(u.Hostname())
		}
	}
	return ""
}

func tlsxArgs(kind, target, _ string) []string {
	if kind == URL {
		// tlsx wants the host, with the port if the URL names one.
		if u, err := url.Parse(target); err == nil && u.Host != "" {
			target = u.Host
		}
	}
	return []string{"-u", target, "-json", "-silent"}
}

var tlsVersions = map[string]string{"tls10": "TLS 1.0", "tls11": "TLS 1.1", "tls12": "TLS 1.2", "tls13": "TLS 1.3", "ssl30": "SSL 3.0"}

func parseTlsx(kind, target, _ string, stdout []byte) ([]Finding, string, error) {
	type rec struct {
		Host       string   `json:"host"`
		Version    string   `json:"tls_version"`
		NotAfter   string   `json:"not_after"`
		SubjectCN  string   `json:"subject_cn"`
		SubjectAN  []string `json:"subject_an"`
		IssuerCN   string   `json:"issuer_cn"`
		IssuerOrg  []string `json:"issuer_org"`
		Expired    bool     `json:"expired"`
		SelfSigned bool     `json:"self_signed"`
		Mismatched bool     `json:"mismatched"`
		Revoked    bool     `json:"revoked"`
		Untrusted  bool     `json:"untrusted"`
	}
	recs, err := jsonLines(stdout, func(r *rec) bool { return r.Host != "" })
	if err != nil {
		return nil, "", err
	}
	if len(recs) == 0 {
		// tlsx prints nothing when the handshake fails.
		return nil, "no TLS service answered", nil
	}
	host := targetHost(kind, target)
	var out []Finding
	seen := map[string]bool{}
	for _, r := range recs {
		if r.SubjectCN != "" {
			out = append(out, fact("Certificate subject", r.SubjectCN))
		}
		if issuer := joinNonEmpty(append([]string{r.IssuerCN}, r.IssuerOrg...)); issuer != "" {
			out = append(out, fact("Certificate issuer", issuer))
		}
		if day, _, _ := strings.Cut(r.NotAfter, "T"); day != "" {
			out = append(out, fact("Certificate valid until", day))
		}
		if r.Version != "" {
			v := tlsVersions[r.Version]
			if v == "" {
				v = r.Version
			}
			out = append(out, fact("TLS version", v))
		}
		for _, p := range []struct {
			is   bool
			what string
		}{
			{r.Expired, "expired"}, {r.SelfSigned, "self-signed"}, {r.Revoked, "revoked"}, {r.Untrusted, "not from a trusted authority"},
			// A certificate is rarely issued for a bare IP address, so a
			// mismatch says nothing there.
			{r.Mismatched && kind != IPAddress, "does not match the host name"},
		} {
			if p.is {
				out = append(out, fact("Certificate problem", p.what))
			}
		}
		// The other names on the certificate are hosts run by the same party.
		for _, name := range append([]string{r.SubjectCN}, r.SubjectAN...) {
			name = hostName(name)
			if name == "" || strings.Contains(name, "*") || name == host || seen[name] || !strings.Contains(name, ".") {
				continue
			}
			seen[name] = true
			f := Finding{Type: Hostname, Value: name, Details: map[string]string{"from": "certificate"}}
			if kind == Domain && strings.HasSuffix(name, "."+host) {
				f = Finding{Type: Subdomain, Value: name}
			}
			out = append(out, f)
		}
	}
	return out, "", nil
}

func parseWafw00f(stdout []byte) ([]Finding, string, error) {
	var doc []struct {
		Detected     bool   `json:"detected"`
		Firewall     string `json:"firewall"`
		Manufacturer string `json:"manufacturer"`
		URL          string `json:"url"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &doc); err != nil {
		return nil, "", err
	}
	if len(doc) == 0 {
		return nil, "", errors.New("the report is empty; the tool's output format may have changed")
	}
	var out []Finding
	for _, d := range doc {
		if !d.Detected || d.Firewall == "" || d.Firewall == "None" {
			continue
		}
		f := fact("WAF", d.Firewall)
		if d.Manufacturer != "" && d.Manufacturer != "None" {
			f.Details = map[string]string{"maker": d.Manufacturer}
		}
		out = append(out, f)
	}
	if len(out) == 0 {
		return nil, "no firewall detected", nil
	}
	return out, "", nil
}

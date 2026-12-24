package scan

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otinstaller/otinstaller/internal/registry"
)

// The fixtures below are trimmed from real output of the pinned versions.

func TestParseSherlock(t *testing.T) {
	csv := "username,name,url_main,url_user,exists,http_status,response_time_s\n" +
		"github,GitHub,https://www.github.com/,https://www.github.com/github,Claimed,200,1.6\n" +
		"github,Nope,https://nope.example/,https://nope.example/github,Available,404,0.2\n"
	got, _, err := parseSherlock([]byte(csv))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "GitHub" || got[0].Value != "https://www.github.com/github" || got[0].Type != Account {
		t.Errorf("got %+v; want only the claimed GitHub account", got)
	}
	// A renamed column is a format change, not "no results".
	if _, _, err := parseSherlock([]byte("user,site,link\n")); err == nil {
		t.Error("parseSherlock accepted a CSV without the expected columns")
	}
}

func TestParseMaigret(t *testing.T) {
	doc := `{
	  "GitHub": {"url_user": "https://github.com/github", "status": {"status": "Claimed",
	    "ids": {"fullname": "GitHub", "location": "United States of America", "image": "https://x/y.png", "_extractor": "GitHub API", "follower_count": 9},
	    "tags": ["coding"]}},
	  "Ghost": {"url_user": "https://ghost.example/github", "status": {"status": "Available"}},
	  "Broken": "not an object"
	}`
	got, _, err := parseMaigret([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d findings; want 1", len(got))
	}
	d := got[0].Details
	if d["fullname"] != "GitHub" || d["tags"] != "coding" {
		t.Errorf("details = %v; want fullname and tags", d)
	}
	if _, ok := d["image"]; ok {
		t.Error("image URL should be left out of details")
	}
	if _, ok := d["_extractor"]; ok {
		t.Error("internal fields should be left out of details")
	}
	if got, _, err := parseMaigret([]byte("{}")); err != nil || len(got) != 0 {
		t.Errorf("empty report = %v, %v; want no findings and no error", got, err)
	}
}

func TestParseSocialscan(t *testing.T) {
	doc := `{"github": [
	  {"platform": "Tumblr", "available": "False", "valid": "False", "success": "False", "message": "ServerDisconnectedError"},
	  {"platform": "Twitter", "available": "False", "valid": "True", "success": "True", "link": "https://twitter.com/github"},
	  {"platform": "Lastfm", "available": "True", "valid": "True", "success": "True"}
	]}`
	got, note, err := parseSocialscan(Username, []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Value != "https://twitter.com/github" {
		t.Errorf("got %+v; want only the taken Twitter name", got)
	}
	if note != "1 of 3 platforms could not be checked" {
		t.Errorf("note = %q", note)
	}
	// The same result for an email is a registration, not a profile.
	got, _, _ = parseSocialscan(Email, []byte(doc))
	if len(got) != 1 || got[0].Type != Registration || got[0].Name != "Twitter" {
		t.Errorf("email result = %+v", got)
	}
}

func TestParseHolehe(t *testing.T) {
	csv := "name,domain,method,frequent_rate_limit,rateLimit,exists,emailrecovery,phoneNumber,others\n" +
		"aboutme,about.me,register,False,True,False,,,\n" +
		"twitter,twitter.com,register,False,False,True,ex****@gmail.com,,\n" +
		"spotify,spotify.com,register,True,False,False,,,\n"
	got, note, err := parseHolehe([]byte(csv))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Value != "twitter.com" || got[0].Details["recovery_email"] != "ex****@gmail.com" {
		t.Errorf("got %+v", got)
	}
	if note != "1 of 3 sites rate-limited the check" {
		t.Errorf("note = %q", note)
	}
}

func TestParseSubfinder(t *testing.T) {
	out := `{"host":"smtp.example.com","input":"example.com","source":"crtname"}
{"host":"SMTP.example.com","input":"example.com","source":"anubis"}
{"host":"www.example.com","input":"example.com","source":"crtname"}
`
	got, _, err := parseSubfinder([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Value != "smtp.example.com" || got[0].Details["via"] != "anubis, crtname" {
		t.Errorf("got %+v; want smtp merged across both sources", got)
	}
	if got, _, err := parseSubfinder(nil); err != nil || len(got) != 0 {
		t.Errorf("no output = %v, %v; want no findings and no error", got, err)
	}
	if _, _, err := parseSubfinder([]byte("smtp.example.com\nwww.example.com\n")); err == nil {
		t.Error("plain-text output should be reported as a format change")
	}
}

func TestParseHarvester(t *testing.T) {
	doc := `{"asns":["AS1"],"hosts":["*.example.com","a.example.com:192.0.2.1","a.example.com:2001:db8::1","b.example.com"],"emails":["Info@Example.com"],"ips":["192.0.2.9"]}`
	got, _, err := parseHarvester([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("got %d findings; want 2 subdomains, 1 email, 1 ip: %+v", len(got), got)
	}
	if got[0].Value != "a.example.com" || got[0].Details["ip"] != "192.0.2.1, 2001:db8::1" {
		t.Errorf("first host = %+v; want both addresses kept intact", got[0])
	}
	if got[2].Type != EmailAddr || got[2].Value != "info@example.com" {
		t.Errorf("email = %+v", got[2])
	}
}

func TestParseDnstwist(t *testing.T) {
	doc := `[{"dns_a":["104.20.23.154"],"domain":"example.com","fuzzer":"*original"},
	 {"dns_a":["103.168.172.37"],"dns_mx":[""],"domain":"exampler.com","fuzzer":"addition"}]`
	got, _, err := parseDnstwist([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Value != "exampler.com" || got[0].Details["technique"] != "addition" {
		t.Errorf("got %+v; want only the look-alike, not the original", got)
	}
	if _, ok := got[0].Details["mail"]; ok {
		t.Error("an empty MX record should not become a detail")
	}
}

func TestParsePhoneinfoga(t *testing.T) {
	out := "Running scan for phone number +14155550100...\n\nResults for googlesearch\nSocial media:\n\tURL: https://www.google.com/search?q=a\n\n\tURL: https://www.google.com/search?q=b\nReputation:\n\tURL: https://www.google.com/search?q=c\n\nResults for local\nRaw local: 4155550100\nCountry: US\n\n2 scanner(s) succeeded\n"
	got, _, err := parsePhoneinfoga([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	var links, facts []Finding
	for _, f := range got {
		if f.Type == SearchLink {
			links = append(links, f)
		} else {
			facts = append(facts, f)
		}
	}
	if len(links) != 3 || links[2].Name != "Reputation" || links[0].Value != "https://www.google.com/search?q=a" {
		t.Errorf("links = %+v", links)
	}
	if len(facts) != 2 || facts[1].Name != "Country" || facts[1].Value != "US" || facts[1].Details["scanner"] != "local" {
		t.Errorf("facts = %+v", facts)
	}
	if _, _, err := parsePhoneinfoga([]byte("Usage: phoneinfoga [command]\n")); err == nil {
		t.Error("output with no results section should be an error")
	}
}

func TestMerge(t *testing.T) {
	in := []Finding{
		{Type: Account, Name: "Zeta", Value: "https://zeta.example/u", Sources: []string{"sherlock"}},
		{Type: Account, Name: "GitHub", Value: "https://www.github.com/U/", Sources: []string{"sherlock"}},
		{Type: Account, Name: "GitHub", Value: "https://github.com/u", Sources: []string{"maigret"}, Details: map[string]string{"fullname": "U"}},
		{Type: Account, Name: "Alpha", Value: "https://alpha.example/u", Sources: []string{"maigret"}},
		{Type: Registration, Name: "Twitter", Value: "twitter", Sources: []string{"socialscan"}},
		{Type: Registration, Name: "twitter", Value: "twitter.com", Sources: []string{"holehe"}},
	}
	got := Merge(in)
	if len(got) != 4 {
		t.Fatalf("got %d findings; want 4: %+v", len(got), got)
	}
	gh := got[0] // confirmed by two tools, so listed first
	if gh.Name != "GitHub" || strings.Join(gh.Sources, ",") != "maigret,sherlock" || gh.Details["fullname"] != "U" {
		t.Errorf("merged GitHub = %+v", gh)
	}
	if got[1].Name != "Alpha" || got[2].Name != "Zeta" {
		t.Errorf("single-source accounts should follow alphabetically: %s, %s", got[1].Name, got[2].Name)
	}
	if tw := got[3]; tw.Value != "twitter.com" || len(tw.Sources) != 2 {
		t.Errorf("merged registration = %+v; want the domain kept and both sources", tw)
	}
}

func TestNormalize(t *testing.T) {
	good := map[[2]string]string{
		{Username, "@John_Doe"}:               "John_Doe",
		{Email, " a.b@example.co.uk "}:        "a.b@example.co.uk",
		{Domain, "Example.COM."}:              "example.com",
		{Phone, "+1 (415) 555-0100"}:          "+14155550100",
		{IPAddress, " 192.0.2.1 "}:            "192.0.2.1",
		{IPAddress, "[2001:DB8::1]"}:          "2001:db8::1",
		{IPAddress, "::ffff:192.0.2.1"}:       "192.0.2.1",
		{URL, "Example.COM/a?b=1#top"}:        "https://example.com/a?b=1",
		{URL, "http://example.com:8080/"}:     "http://example.com:8080/",
		{URL, "https://[2001:db8::1]:8443/x"}: "https://[2001:db8::1]:8443/x",
	}
	for in, want := range good {
		if got, err := Normalize(in[0], in[1]); err != nil || got != want {
			t.Errorf("Normalize(%s, %q) = %q, %v; want %q", in[0], in[1], got, err, want)
		}
	}
	// None of these may reach a tool's command line.
	bad := [][2]string{
		{Username, "--proxy=evil"}, {Username, "a b"}, {Username, ""},
		{Email, "-x@example.com"}, {Email, "no-at-sign"}, {Email, "a@b"},
		{Domain, "-d.example.com"}, {Domain, "https://example.com"}, {Domain, "example"}, {Domain, "exa mple.com"},
		{Phone, "4155550100"}, {Phone, "+12"}, {Phone, "+1415abc0100"},
		{IPAddress, "192.0.2"}, {IPAddress, "fe80::1%eth0"}, {IPAddress, "-6"}, {IPAddress, "example.com"},
		{URL, "ftp://example.com/x"}, {URL, "https://user:pw@example.com"}, {URL, "https://exa mple.com"},
		{URL, "-u"}, {URL, "https://"}, {URL, "javascript:alert(1)"}, {URL, "https://example.com/a b"},
		{"file", "report.pdf"},
	}
	for _, in := range bad {
		if got, err := Normalize(in[0], in[1]); err == nil {
			t.Errorf("Normalize(%s, %q) = %q; want an error", in[0], in[1], got)
		}
	}
}

func TestFor(t *testing.T) {
	names := func(as []*Adapter) string {
		var out []string
		for _, a := range as {
			out = append(out, a.Tool)
		}
		return strings.Join(out, ",")
	}
	def, _ := For(Domain, nil)
	if names(def) != "subfinder,theharvester,dnsx,checkdmarc" {
		t.Errorf("default domain tools = %s; dnstwist, httpx and tlsx must be opt-in", names(def))
	}
	// One tool can be a default for one kind and opt-in for another.
	if def, _ := For(URL, nil); names(def) != "httpx,tlsx" {
		t.Errorf("default url tools = %s", names(def))
	}
	if picked, err := For(IPAddress, []string{"httpx"}); err != nil || names(picked) != "httpx" {
		t.Errorf("httpx for an IP address = %s, %v", names(picked), err)
	}
	picked, err := For(Domain, []string{"DNStwist", "subfinder", "dnstwist"})
	if err != nil || names(picked) != "dnstwist,subfinder" {
		t.Errorf("picked = %s, %v", names(picked), err)
	}
	if _, err := For(Username, []string{"holehe"}); err == nil {
		t.Error("holehe should be rejected for a username scan")
	}
}

// Every adapter must point at a registry tool that accepts the target kind.
func TestAdaptersMatchRegistry(t *testing.T) {
	reg, err := registry.Load("", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, ad := range Adapters {
		tool, ok := reg.Get(ad.Tool)
		if !ok {
			t.Errorf("adapter %s has no registry manifest", ad.Tool)
			continue
		}
		for _, k := range ad.Kinds {
			if !contains(tool.Inputs, k) {
				t.Errorf("adapter %s scans %s, but its manifest inputs are %v", ad.Tool, k, tool.Inputs)
			}
		}
	}
}

// A scan with no tools named must not connect to the target, except for
// a URL, where connecting is what was asked for.
func TestDefaultToolsOnlyLookTheTargetUp(t *testing.T) {
	reg, err := registry.Load("", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range Kinds {
		defaults, _ := Tools(kind)
		if len(defaults) == 0 {
			t.Errorf("no tool scans a %s by default", kind)
		}
		for _, name := range defaults {
			if tool, ok := reg.Get(name); ok && tool.ActiveScan && kind != URL {
				t.Errorf("%s sends traffic to its target and is a default for %s scans", name, kind)
			}
		}
	}
}

func TestDetect(t *testing.T) {
	for in, want := range map[string][2]string{
		"johndoe":               {Username, ""},
		"@john.doe":             {Username, ""},
		"john_doe":              {Username, ""},
		"jane@example.com":      {Email, ""},
		"example.com":           {Domain, ""},
		"john.doe":              {Domain, Username}, // a domain by its form, and a common shape of username
		"Sub.Example.co.uk.":    {Domain, ""},
		"+1 415 555 0100":       {Phone, ""},
		"192.0.2.1":             {IPAddress, ""},
		"2001:db8::1":           {IPAddress, ""},
		"https://example.com/a": {URL, ""},
		"example.com/login?x=1": {URL, ""},
		"john.123":              {Username, ""}, // no such top-level domain
	} {
		kind, also, err := Detect(in)
		if err != nil || kind != want[0] || also != want[1] {
			t.Errorf("Detect(%q) = %q, %q, %v; want %q, %q", in, kind, also, err, want[0], want[1])
		}
		// What Detect picks, Normalize must accept.
		if _, err := Normalize(kind, in); err != nil {
			t.Errorf("Detect(%q) picked %s, which Normalize rejects: %v", in, kind, err)
		}
	}
	for _, in := range []string{"", "   ", "two words", "--flag"} {
		if kind, _, err := Detect(in); err == nil {
			t.Errorf("Detect(%q) = %q; want an error", in, kind)
		}
	}
}

func TestParseDnsx(t *testing.T) {
	out := `{"host":"example.com","ttl":298,"resolver":["1.0.0.1:53"],"a":["104.20.23.154"],"aaaa":["2606:4700:10::6814:179a"],"mx":[""],"ns":["hera.ns.cloudflare.com."],"txt":["v=spf1 -all"],"status_code":"NOERROR"}` + "\n"
	got, _, err := parseDnsx(Domain, []byte(out))
	if err != nil {
		t.Fatal(err)
	}
	var have []string
	for _, f := range got {
		if f.Type != DNSRecord {
			t.Errorf("%+v is not a DNS record", f)
		}
		have = append(have, f.Name+" "+f.Value)
	}
	want := "A 104.20.23.154|AAAA 2606:4700:10::6814:179a|NS hera.ns.cloudflare.com|TXT v=spf1 -all"
	if strings.Join(have, "|") != want {
		t.Errorf("records = %s\n   want  %s (the null MX left out, the name server without its dot)", strings.Join(have, "|"), want)
	}

	ptr := `{"host":"1.1.1.1","ptr":["one.one.one.one"],"status_code":"NOERROR"}` + "\n"
	got, _, err = parseDnsx(IPAddress, []byte(ptr))
	if err != nil || len(got) != 1 || got[0].Type != Hostname || got[0].Value != "one.one.one.one" {
		t.Errorf("reverse lookup = %+v, %v", got, err)
	}
	// A name that does not resolve prints nothing.
	if got, _, err := parseDnsx(Domain, nil); err != nil || len(got) != 0 {
		t.Errorf("no output = %v, %v; want no findings and no error", got, err)
	}
	if _, _, err := parseDnsx(Domain, []byte("example.com [A] [104.20.23.154]\n")); err == nil {
		t.Error("plain-text output should be reported as a format change")
	}
}

func TestParseCheckdmarc(t *testing.T) {
	doc := `{"domain":"iana.org","base_domain":"iana.org","dnssec":true,
	 "soa":{"record":"ns.icann.org. noc.dns.icann.org. 1 2 3 4 5"},
	 "ns":{"hostnames":["ns.icann.org","a.iana-servers.net"],"warnings":[]},
	 "mx":{"hosts":[{"preference":10,"hostname":"pechora1.icann.org","addresses":["192.0.33.71","2620:0:2d0:201::1:71"],"dnssec":true}],"warnings":[]},
	 "mta_sts":{"valid":false,"error":"An MTA-STS DNS record does not exist.","warnings":[]},
	 "spf":{"record":"v=spf1 redirect=icann.org","valid":true,"dns_lookups":4,"warnings":[]},
	 "dmarc":{"record":"v=DMARC1; p=none;fo=1;","location":"iana.org","valid":true,
	   "warnings":["A p tag value of none makes DMARC unenforced on email sent as iana.org."],
	   "tags":{"v":{"value":"DMARC1","explicit":true},"p":{"value":"none","explicit":true},"pct":{"value":100,"explicit":false}}}}`
	got, _, err := parseCheckdmarc([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	facts := map[string]Finding{}
	var records []string
	for _, f := range got {
		if f.Type == Fact {
			facts[f.Name] = f
		} else {
			records = append(records, f.Name+" "+f.Value)
		}
	}
	if facts["SPF"].Value != "v=spf1 redirect=icann.org" || facts["DMARC policy"].Value != "none" || facts["DNSSEC"].Value != "enabled" {
		t.Errorf("facts = %+v", facts)
	}
	if !strings.Contains(facts["DMARC"].Details["warnings"], "unenforced") {
		t.Errorf("DMARC = %+v; want the warning kept", facts["DMARC"])
	}
	if _, ok := facts["MTA-STS"]; ok {
		t.Error("an absent MTA-STS policy should not be listed")
	}
	if strings.Join(records, "|") != "MX pechora1.icann.org|NS ns.icann.org|NS a.iana-servers.net" {
		t.Errorf("records = %v", records)
	}

	// No SPF and no DMARC record is a finding, not an absence of one.
	bare := `{"domain":"bare.example","dnssec":false,"soa":{"record":"x"},"ns":{"hostnames":[]},"mx":{"hosts":[]},
	 "spf":{"record":null,"valid":false,"error":"bare.example does not have a SPF TXT record"},
	 "dmarc":{"record":null,"valid":false,"error":"A DMARC record does not exist for this domain or its base domain"}}`
	got, _, err = parseCheckdmarc([]byte(bare))
	if err != nil || len(got) != 3 || got[0].Value != "none" || got[1].Value != "none" || got[2].Value != "not enabled" {
		t.Errorf("bare domain = %+v, %v; want SPF none, DMARC none, DNSSEC not enabled", got, err)
	}

	gone := `{"domain":"nonexistent-host.invalid","dnssec":false,"soa":{"record":null,"error":"The domain nonexistent-host.invalid does not exist."},"ns":{"hostnames":[]},"mx":{"hosts":[]},"spf":{"record":null},"dmarc":{"record":null}}`
	got, note, err := parseCheckdmarc([]byte(gone))
	if err != nil || len(got) != 0 || !strings.Contains(note, "does not exist") {
		t.Errorf("unregistered domain = %+v, %q, %v; want no findings and a note", got, note, err)
	}
	if _, _, err := parseCheckdmarc([]byte(`[{"domain":"a.example"}]`)); err == nil {
		t.Error("a list in place of a report should be an error")
	}
	if _, _, err := parseCheckdmarc([]byte(`{"results":[]}`)); err == nil {
		t.Error("a report that names no domain should be an error")
	}
}

func TestParseIPinfo(t *testing.T) {
	doc := `{"ip":"1.1.1.1","hostname":"one.one.one.one","anycast":true,"city":"Brisbane","region":"Queensland","country":"AU",
	 "country_name":"Australia","country_flag":{"emoji":"x","unicode":"U+1F1E6"},"loc":"-27.4679,153.0281","org":"AS13335 Cloudflare, Inc.","postal":"9010","timezone":"Australia/Brisbane"}`
	got, _, err := parseIPinfo([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]string{}
	for _, f := range got {
		by[f.Type+" "+f.Name] = f.Value
	}
	if by["fact Location"] != "Brisbane, Queensland, Australia" || by["fact Network"] != "AS13335 Cloudflare, Inc." || by["hostname "] != "one.one.one.one" {
		t.Errorf("got %v", by)
	}
	if !strings.HasPrefix(by["fact Anycast"], "yes") {
		t.Errorf("anycast = %q; a reader must be told the location is one of many", by["fact Anycast"])
	}
	got, _, err = parseIPinfo([]byte(`{"ip":"192.0.2.1","bogon":true,"country_flag":{},"continent":{}}`))
	if err != nil || len(got) != 1 || !strings.HasPrefix(got[0].Value, "bogon") {
		t.Errorf("reserved address = %+v, %v", got, err)
	}
	if _, _, err := parseIPinfo([]byte(`{"error":"rate limited"}`)); err == nil {
		t.Error("a reply without an address should be an error")
	}
}

func TestParseCdncheck(t *testing.T) {
	out := `{"timestamp":"2026-12-06T02:06:34+05:30","input":"1.1.1.1","ip":"1.1.1.1","waf":true,"waf_name":"cloudflare"}` + "\n" +
		`{"timestamp":"2026-12-06T02:06:36+05:30","input":"8.8.8.8","ip":"8.8.8.8","cdn":true,"cdn_name":"google"}` + "\n"
	got, _, err := parseCdncheck([]byte(out))
	if err != nil || len(got) != 2 || got[0].Name != "WAF" || got[0].Value != "cloudflare" || got[1].Name != "CDN" || got[1].Value != "google" {
		t.Errorf("got %+v, %v", got, err)
	}
	got, note, err := parseCdncheck(nil)
	if err != nil || len(got) != 0 || note == "" {
		t.Errorf("an address in no list = %+v, %q, %v; want a note saying so", got, note, err)
	}
}

func TestParseHttpx(t *testing.T) {
	out := `{"timestamp":"t","cdn_name":"cloudflare","cdn_type":"waf","port":"443","url":"https://www.iana.org","input":"https://www.iana.org","title":"Internet Assigned\n Numbers Authority","scheme":"https","webserver":"cloudflare","host":"www.iana.org","a":["104.18.24.232"],"aaaa":["2606:4700::6812:19e8"],"tech":["Cloudflare","PHP:8.2","HTTP/3"],"status_code":200,"failed":false,"cdn":true}` + "\n"
	got, note, err := parseHttpx(URL, "https://www.iana.org/", "", []byte(out))
	if err != nil || note != "" {
		t.Fatal(err, note)
	}
	by := map[string]string{}
	var ips, tech []string
	for _, f := range got {
		switch f.Type {
		case Fact:
			by[f.Name] = f.Value
		case IP:
			ips = append(ips, f.Value)
		case Technology:
			tech = append(tech, f.Value+"/"+f.Details["version"])
		}
	}
	if by["Page title"] != "Internet Assigned Numbers Authority" || by["HTTP status"] != "200" || by["WAF"] != "cloudflare" || by["Web server"] != "cloudflare" {
		t.Errorf("facts = %v", by)
	}
	if _, ok := by["Answers at"]; ok {
		t.Error("the URL that was asked for is not worth reporting back")
	}
	if strings.Join(tech, " ") != "Cloudflare/ PHP/8.2 HTTP/3/" {
		t.Errorf("technologies = %v; want the version split off the name", tech)
	}
	if len(ips) != 2 {
		t.Errorf("addresses = %v", ips)
	}
	// A bare domain is answered at some URL, which is worth knowing.
	got, _, _ = parseHttpx(Domain, "www.iana.org", "", []byte(out))
	if got[0].Name != "Answers at" || got[0].Value != "https://www.iana.org" {
		t.Errorf("first finding for a domain = %+v", got[0])
	}

	dead := `{"timestamp":"t","url":"https://nonexistent-host.invalid","input":"https://nonexistent-host.invalid","error":"cause=\"no address found for host\"","status_code":0,"failed":true}` + "\n"
	got, note, err = parseHttpx(URL, "https://nonexistent-host.invalid", "", []byte(dead))
	if err != nil || len(got) != 0 || note != "no response: no address found for host" {
		t.Errorf("unreachable host = %+v, %q, %v", got, note, err)
	}
	if _, _, err := parseHttpx(URL, "https://x.example", "", []byte("https://x.example [200]\n")); err == nil {
		t.Error("plain-text output should be reported as a format change")
	}
}

func TestParseTlsx(t *testing.T) {
	out := `{"timestamp":"t","host":"example.com","ip":"192.0.2.7","port":"443","probe_status":true,"tls_version":"tls13","cipher":"TLS_AES_128_GCM_SHA256","expired":true,"mismatched":true,"not_before":"2026-11-24T23:48:34Z","not_after":"2027-02-22T23:53:08Z","subject_dn":"CN=example.com","subject_cn":"example.com","subject_an":["example.com","*.example.com","Mail.Example.com","example.net"],"issuer_cn":"Cloudflare TLS Issuing ECC CA 3","issuer_org":["SSL Corporation"],"wildcard_certificate":true,"sni":"example.com"}` + "\n"
	got, _, err := parseTlsx(Domain, "example.com", "", []byte(out))
	if err != nil {
		t.Fatal(err)
	}
	by := map[string][]string{}
	for _, f := range got {
		k := f.Type + " " + f.Name
		by[k] = append(by[k], f.Value)
	}
	if strings.Join(by["fact Certificate valid until"], "") != "2027-02-22" || strings.Join(by["fact TLS version"], "") != "TLS 1.3" ||
		strings.Join(by["fact Certificate issuer"], "") != "Cloudflare TLS Issuing ECC CA 3, SSL Corporation" {
		t.Errorf("facts = %v", by)
	}
	if strings.Join(by["fact Certificate problem"], "|") != "expired|does not match the host name" {
		t.Errorf("problems = %v", by["fact Certificate problem"])
	}
	// The target itself and the wildcard are not findings; a name under the
	// domain is a subdomain, and any other name a related host.
	if strings.Join(by["subdomain "], "|") != "mail.example.com" || strings.Join(by["hostname "], "|") != "example.net" {
		t.Errorf("names = subdomains %v, hosts %v", by["subdomain "], by["hostname "])
	}

	// By IP address every name is a related host, and a mismatch means nothing.
	got, _, _ = parseTlsx(IPAddress, "192.0.2.7", "", []byte(out))
	hosts := 0
	for _, f := range got {
		if f.Type == Hostname {
			hosts++
		}
		if f.Type == Subdomain || f.Value == "does not match the host name" {
			t.Errorf("unexpected finding for an IP address: %+v", f)
		}
	}
	if hosts != 3 {
		t.Errorf("%d host names; want example.com, mail.example.com and example.net", hosts)
	}

	got, note, err := parseTlsx(URL, "https://example.com", "", nil)
	if err != nil || len(got) != 0 || note == "" {
		t.Errorf("no handshake = %+v, %q, %v; want a note saying so", got, note, err)
	}
	if args := tlsxArgs(URL, "https://example.com:8443/login?x=1", ""); args[1] != "example.com:8443" {
		t.Errorf("tlsx is given %q; want the URL's host and port", args[1])
	}
}

func TestParseWafw00f(t *testing.T) {
	doc := `[{"detected": true, "firewall": "Cloudflare", "manufacturer": "Cloudflare Inc.", "trigger_url": "https://example.com/?a=b", "url": "https://example.com"}]`
	got, _, err := parseWafw00f([]byte(doc))
	if err != nil || len(got) != 1 || got[0].Name != "WAF" || got[0].Value != "Cloudflare" || got[0].Details["maker"] != "Cloudflare Inc." {
		t.Errorf("got %+v, %v", got, err)
	}
	none := `[{"detected": false, "firewall": "None", "manufacturer": "None", "trigger_url": null, "url": "http://scanme.nmap.org"}]`
	got, note, err := parseWafw00f([]byte(none))
	if err != nil || len(got) != 0 || note != "no firewall detected" {
		t.Errorf("no firewall = %+v, %q, %v", got, note, err)
	}
	if _, _, err := parseWafw00f([]byte("[]")); err == nil {
		t.Error("an empty report should be an error")
	}
}

// Two tools that name the same value for a field agree; two that differ
// are both shown.
func TestMergeFacts(t *testing.T) {
	got := Merge([]Finding{
		{Type: Fact, Name: "WAF", Value: "cloudflare", Sources: []string{"httpx"}},
		{Type: Fact, Name: "Web server", Value: "cloudflare", Sources: []string{"httpx"}},
		{Type: Fact, Name: "WAF", Value: "Cloudflare", Sources: []string{"wafw00f"}, Details: map[string]string{"maker": "Cloudflare Inc."}},
		{Type: Fact, Name: "WAF", Value: "akamai", Sources: []string{"cdncheck"}},
		{Type: DNSRecord, Name: "MX", Value: "mx.example.com", Sources: []string{"dnsx"}},
		{Type: DNSRecord, Name: "MX", Value: "MX.example.com", Sources: []string{"checkdmarc"}, Details: map[string]string{"ip": "192.0.2.1"}},
		{Type: DNSRecord, Name: "NS", Value: "mx.example.com", Sources: []string{"dnsx"}},
	})
	if len(got) != 5 {
		t.Fatalf("got %d findings; want 5: %+v", len(got), got)
	}
	if got[0].Name != "WAF" || strings.Join(got[0].Sources, ",") != "httpx,wafw00f" || got[0].Details["maker"] == "" {
		t.Errorf("merged WAF = %+v", got[0])
	}
	if got[1].Name != "Web server" || got[2].Value != "akamai" {
		t.Errorf("facts should keep the order the tools gave them: %+v", got[:3])
	}
	if got[3].Name != "MX" || len(got[3].Sources) != 2 || got[3].Details["ip"] != "192.0.2.1" {
		t.Errorf("merged MX = %+v", got[3])
	}
}

// A tool that reads its targets from standard input is given them there.
func TestRunFeedsStandardInput(t *testing.T) {
	ad := &Adapter{
		Tool: "reader", Kinds: []string{Domain},
		Args:  func(_, _, _ string) []string { return []string{"-json"} },
		Stdin: func(_, target string) string { return target + "\n" },
		Parse: func(_, _, _ string, out []byte) ([]Finding, string, error) { return parseSubfinder(out) },
	}
	var fed string
	run := func(_ context.Context, _ string, _ []string, _ string, stdin []byte) ([]byte, []byte, error) {
		fed = string(stdin)
		return []byte(`{"host":"a.example.com"}` + "\n"), nil, nil
	}
	rep := Run(context.Background(), Domain, "example.com", []*Adapter{ad}, run, time.Minute, nil)
	if fed != "example.com\n" || len(rep.Findings) != 1 {
		t.Errorf("stdin = %q, findings = %d", fed, len(rep.Findings))
	}
}

func TestRunStatuses(t *testing.T) {
	stdoutTool := func(name string) *Adapter {
		return &Adapter{
			Tool: name, Kinds: []string{Domain},
			Args:  func(_, target, _ string) []string { return []string{target} },
			Parse: func(_, _, _ string, out []byte) ([]Finding, string, error) { return parseSubfinder(out) },
		}
	}
	fileTool := &Adapter{
		Tool: "writer", Kinds: []string{Domain}, NeedsDir: true,
		Args: func(_, _, _ string) []string { return nil },
		Parse: func(_, _, dir string, _ []byte) ([]Finding, string, error) {
			data, err := readOne(dir, "out.json")
			if err != nil {
				return nil, "", err
			}
			return parseSubfinder(data)
		},
	}
	adapters := []*Adapter{stdoutTool("good"), stdoutTool("crash"), stdoutTool("slow"), stdoutTool("partial"), fileTool, stdoutTool("silent")}

	var dirs []string
	var mu sync.Mutex
	run := func(ctx context.Context, tool string, _ []string, dir string, _ []byte) ([]byte, []byte, error) {
		mu.Lock()
		dirs = append(dirs, dir)
		mu.Unlock()
		line := func(h string) []byte { return []byte(`{"host":"` + h + `","source":"s"}` + "\n") }
		switch tool {
		case "good":
			return line("a.example.com"), nil, nil
		case "crash":
			return nil, []byte("Traceback\n\x1b[31mValueError: boom\x1b[0m\n"), errors.New("exit status 1")
		case "slow":
			<-ctx.Done()
			return line("slow.example.com"), nil, ctx.Err()
		case "partial": // a non-zero exit after printing results still counts
			return line("a.example.com"), nil, errors.New("exit status 2")
		case "silent": // ran fine, found nothing
			return nil, nil, nil
		}
		return nil, nil, nil // "writer" exits 0 without writing its file
	}

	done := 0
	rep := Run(context.Background(), Domain, "example.com", adapters, run, 150*time.Millisecond, func(ToolResult) { done++ })
	if done != len(adapters) {
		t.Errorf("onDone called %d times; want %d", done, len(adapters))
	}
	by := map[string]ToolResult{}
	for _, r := range rep.Tools {
		by[r.Tool] = r
	}
	for tool, want := range map[string]string{"good": OK, "crash": Failed, "slow": TimedOut, "partial": OK, "writer": Failed, "silent": OK} {
		if by[tool].Status != want {
			t.Errorf("%s status = %q (%s); want %q", tool, by[tool].Status, by[tool].Error, want)
		}
	}
	if !strings.Contains(by["crash"].Error, "ValueError: boom") || strings.Contains(by["crash"].Error, "\x1b") {
		t.Errorf("crash error = %q; want the tool's last line without colour codes", by["crash"].Error)
	}
	if !by["writer"].Unreadable {
		t.Error("results that could not be read should be marked unreadable")
	}
	if !strings.Contains(by["writer"].Error, "could not read") {
		t.Errorf("writer error = %q; a missing results file must not pass as zero findings", by["writer"].Error)
	}
	if by["slow"].Findings != 1 {
		t.Errorf("slow kept %d findings; output printed before a timeout should be kept", by["slow"].Findings)
	}
	// a.example.com from two tools merges into one finding.
	if len(rep.Findings) != 2 {
		t.Fatalf("got %d findings; want a.example.com and slow.example.com: %+v", len(rep.Findings), rep.Findings)
	}
	if strings.Join(rep.Findings[0].Sources, ",") != "good,partial" {
		t.Errorf("sources = %v", rep.Findings[0].Sources)
	}
	for _, d := range dirs {
		if _, err := os.Stat(d); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("working directory %s was not cleaned up", filepath.Base(d))
		}
	}
}

func TestRunCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ad := &Adapter{
		Tool: "t", Kinds: []string{Domain},
		Args:  func(_, _, _ string) []string { return nil },
		Parse: func(_, _, _ string, out []byte) ([]Finding, string, error) { return nil, "", nil },
	}
	run := func(ctx context.Context, _ string, _ []string, _ string, _ []byte) ([]byte, []byte, error) {
		cancel()
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	rep := Run(ctx, Domain, "example.com", []*Adapter{ad}, run, time.Minute, nil)
	if rep.Tools[0].Status != Cancelled {
		t.Errorf("status = %q; want cancelled", rep.Tools[0].Status)
	}
}

// holehe ends with status 1 each time it has written its results. 0.6.1
// took an address with no account anywhere for a failure.
func TestHoleheFindingNothingIsNotAFailure(t *testing.T) {
	ads, err := For(Email, []string{"holehe"})
	if err != nil {
		t.Fatal(err)
	}
	// The first lines of what holehe 1.61 wrote for an address nobody has.
	const csv = "name,domain,method,frequent_rate_limit,rateLimit,exists,emailrecovery,phoneNumber,others\r\n" +
		"aboutme,about.me,register,False,True,False,,,\r\n" +
		"adobe,adobe.com,password recovery,False,False,False,,,\r\n"
	run := func(write bool, stderr string) ToolResult {
		return Run(context.Background(), Email, "nobody@example.com", ads,
			func(_ context.Context, _ string, _ []string, dir string, _ []byte) ([]byte, []byte, error) {
				if write {
					if err := os.WriteFile(filepath.Join(dir, "holehe_1_nobody@example.com_results.csv"), []byte(csv), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				return nil, []byte(stderr), errors.New("exit status 1")
			}, time.Minute, nil).Tools[0]
	}
	if r := run(true, ""); r.Status != OK || r.Note == "" {
		t.Errorf("with its results written: %+v; want ok, and the note on rate limits", r)
	}
	r := run(false, "Traceback (most recent call last):\nhttpx.ConnectError: [Errno 11001] getaddrinfo failed")
	if r.Status != Failed || r.Unreadable || r.Kind != "network" {
		t.Errorf("without results: %+v; want a failure, and why", r)
	}
}

func TestFailureKind(t *testing.T) {
	for out, want := range map[string]string{
		"Traceback (most recent call last):\nModuleNotFoundError: No module named 'x'":                   "module_missing",
		"Traceback (most recent call last):\nUnicodeEncodeError: 'charmap' codec can't encode character": "encoding",
		"requests.exceptions.ConnectionError: HTTPSConnectionPool(host='secret.example')":                "network",
		"ERROR:  Problem while attempting to access data file URL 'https://data.sherlockproject.xyz'":    "network",
		"usage: maigret [-h]\nmaigret: error: unrecognized arguments: --no-such":                         "arguments",
		"Traceback (most recent call last):\nKeyError: 'jane'":                                           "tool_crash",
		"jane was not found": "",
	} {
		if got := failureKind([]byte(out)); got != want {
			t.Errorf("failureKind(%q) = %q; want %q", out, got, want)
		}
	}
}

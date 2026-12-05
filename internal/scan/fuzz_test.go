package scan

import (
	"testing"
)

// fuzzParsers are the parsers of every adapter. A tool's output is whatever
// the tool, and the sites it asked, chose to print, so each parser must take
// any bytes at all without crashing.
var fuzzParsers = []struct {
	name  string
	parse func([]byte) ([]Finding, string, error)
}{
	{"sherlock", parseSherlock},
	{"maigret", parseMaigret},
	{"socialscan username", func(b []byte) ([]Finding, string, error) { return parseSocialscan(Username, b) }},
	{"socialscan email", func(b []byte) ([]Finding, string, error) { return parseSocialscan(Email, b) }},
	{"holehe", parseHolehe},
	{"subfinder", parseSubfinder},
	{"theharvester", parseHarvester},
	{"dnstwist", parseDnstwist},
	{"phoneinfoga", parsePhoneinfoga},
	{"dnsx domain", func(b []byte) ([]Finding, string, error) { return parseDnsx(Domain, b) }},
	{"dnsx ip", func(b []byte) ([]Finding, string, error) { return parseDnsx(IPAddress, b) }},
	{"checkdmarc", parseCheckdmarc},
	{"ipinfo", parseIPinfo},
	{"cdncheck", parseCdncheck},
	{"httpx url", func(b []byte) ([]Finding, string, error) { return parseHttpx(URL, "https://example.com/", "", b) }},
	{"httpx domain", func(b []byte) ([]Finding, string, error) { return parseHttpx(Domain, "example.com", "", b) }},
	{"tlsx url", func(b []byte) ([]Finding, string, error) { return parseTlsx(URL, "https://example.com/", "", b) }},
	{"tlsx domain", func(b []byte) ([]Finding, string, error) { return parseTlsx(Domain, "example.com", "", b) }},
	{"wafw00f", parseWafw00f},
}

// fuzzSeeds are one piece of real output per format, for the fuzzer to start
// from, and a few inputs that are no format at all.
var fuzzSeeds = []string{
	// sherlock
	"username,name,url_main,url_user,exists,http_status,response_time_s\n" +
		"github,GitHub,https://www.github.com/,https://www.github.com/github,Claimed,200,1.6\n",
	// maigret
	`{"GitHub": {"url_user": "https://github.com/github", "status": {"status": "Claimed", "ids": {"fullname": "GitHub", "follower_count": 9}, "tags": ["coding"]}}, "Broken": "not an object"}`,
	// socialscan
	`{"github": [{"platform": "Twitter", "available": "False", "valid": "True", "success": "True", "link": "https://twitter.com/github"}, {"platform": "Tumblr", "available": "False", "valid": "False", "success": "False", "message": "x"}]}`,
	// holehe
	"name,domain,method,frequent_rate_limit,rateLimit,exists,emailrecovery,phoneNumber,others\n" +
		"twitter,twitter.com,register,False,False,True,ex****@gmail.com,,\n",
	// subfinder
	`{"host":"smtp.example.com","input":"example.com","source":"crtname"}` + "\n",
	// theharvester
	`{"asns":["AS1"],"hosts":["*.example.com","a.example.com:192.0.2.1","a.example.com:2001:db8::1"],"emails":["Info@Example.com"],"ips":["192.0.2.9"]}`,
	// dnstwist
	`[{"dns_a":["104.20.23.154"],"domain":"example.com","fuzzer":"*original"},{"dns_a":["103.168.172.37"],"dns_mx":[""],"domain":"exampler.com","fuzzer":"addition"}]`,
	// phoneinfoga
	"Running scan for phone number +14155550100...\n\nResults for googlesearch\nSocial media:\n\tURL: https://www.google.com/search?q=a\n\nResults for local\nRaw local: 4155550100\nCountry: US\n\n2 scanner(s) succeeded\n",
	// dnsx, forward and reverse
	`{"host":"example.com","a":["104.20.23.154"],"aaaa":["2606:4700:10::6814:179a"],"mx":[""],"ns":["hera.ns.cloudflare.com."],"txt":["v=spf1 -all"],"status_code":"NOERROR"}` + "\n",
	`{"host":"1.1.1.1","ptr":["one.one.one.one"],"status_code":"NOERROR"}` + "\n",
	// checkdmarc
	`{"domain":"iana.org","dnssec":true,"soa":{"record":"ns.icann.org. noc.dns.icann.org. 1 2 3 4 5"},"ns":{"hostnames":["ns.icann.org"]},"mx":{"hosts":[{"preference":10,"hostname":"pechora1.icann.org","addresses":["192.0.33.71"]}]},"mta_sts":{"valid":false,"error":"none"},"spf":{"record":"v=spf1 redirect=icann.org","valid":true,"dns_lookups":4,"warnings":[]},"dmarc":{"record":"v=DMARC1; p=none;","valid":true,"warnings":["unenforced"],"tags":{"p":{"value":"none","explicit":true},"pct":{"value":100,"explicit":false}}}}`,
	// ipinfo
	`{"ip":"1.1.1.1","hostname":"one.one.one.one","anycast":true,"city":"Brisbane","region":"Queensland","country":"AU","country_name":"Australia","loc":"-27.4679,153.0281","org":"AS13335 Cloudflare, Inc.","postal":"9010","timezone":"Australia/Brisbane"}`,
	`{"ip":"192.0.2.1","bogon":true}`,
	// cdncheck
	`{"timestamp":"2026-12-06T02:06:34+05:30","input":"1.1.1.1","ip":"1.1.1.1","waf":true,"waf_name":"cloudflare"}` + "\n",
	// httpx, answered and not
	`{"timestamp":"t","cdn_name":"cloudflare","cdn_type":"waf","port":"443","url":"https://www.iana.org","input":"https://www.iana.org","title":"Internet Assigned\n Numbers Authority","scheme":"https","webserver":"cloudflare","host":"www.iana.org","a":["104.18.24.232"],"tech":["Cloudflare","PHP:8.2"],"status_code":200,"failed":false,"cdn":true}` + "\n",
	`{"timestamp":"t","url":"https://nonexistent-host.invalid","input":"https://nonexistent-host.invalid","error":"cause=\"no address found for host\"","status_code":0,"failed":true}` + "\n",
	// tlsx
	`{"timestamp":"t","host":"example.com","ip":"192.0.2.7","port":"443","probe_status":true,"tls_version":"tls13","cipher":"TLS_AES_128_GCM_SHA256","expired":true,"mismatched":true,"not_before":"2026-11-24T23:48:34Z","not_after":"2027-02-22T23:53:08Z","subject_cn":"example.com","subject_an":["example.com","*.example.com","Mail.Example.com"],"issuer_cn":"CA 3","issuer_org":["SSL Corporation"],"wildcard_certificate":true,"sni":"example.com"}` + "\n",
	// wafw00f
	`[{"detected": true, "firewall": "Cloudflare", "manufacturer": "Cloudflare Inc.", "trigger_url": "https://example.com/?a=b", "url": "https://example.com"}]`,
	// No format at all.
	"", "\n", "{}", "[]", "null", "[null]", `{"a":`, "a,b\n1\n", "\xff\xfe\x00", `[{"domain":null,"dns_a":[null]}]`,
}

// FuzzParsers gives every parser the same bytes. A parser may call them a
// format change, or find nothing in them, but it must not crash, and what it
// does report must be of a type a report knows how to show.
//
// The seeds run with the ordinary tests. To look further:
//
//	go test ./internal/scan -run '^$' -fuzz FuzzParsers -fuzztime 2m
func FuzzParsers(f *testing.F) {
	for _, seed := range fuzzSeeds {
		f.Add([]byte(seed))
	}
	known := map[string]bool{}
	for _, typ := range Types {
		known[typ] = true
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, p := range fuzzParsers {
			findings, _, err := p.parse(data)
			if err != nil {
				continue
			}
			// As a scan takes them: without the ones that have no value.
			for _, fd := range present(findings) {
				if !known[fd.Type] {
					t.Errorf("%s: a finding of unknown type %q: %+v", p.name, fd.Type, fd)
				}
			}
		}
	})
}

// Every adapter's parser must be in the fuzz list, so that a new one is not
// left out of it.
func TestEveryToolIsFuzzed(t *testing.T) {
	covered := map[string]bool{}
	for _, p := range fuzzParsers {
		name := p.name
		for i, c := range name {
			if c == ' ' {
				name = name[:i]
				break
			}
		}
		covered[name] = true
	}
	for _, ad := range Adapters {
		if !covered[ad.Tool] {
			t.Errorf("%s has an adapter and no entry in fuzzParsers", ad.Tool)
		}
	}
}

func TestFindingsWithoutAValueAreDropped(t *testing.T) {
	// holehe's CSV with a row whose columns are empty but for "exists".
	rows := "name,domain,method,frequent_rate_limit,rateLimit,exists,emailrecovery,phoneNumber,others\n" +
		",,register,False,False,True,,,\n" +
		"twitter,twitter.com,register,False,False,True,,,\n"
	found, _, err := parseHolehe([]byte(rows))
	if err != nil {
		t.Fatal(err)
	}
	if got := present(found); len(got) != 1 || got[0].Value != "twitter.com" {
		t.Errorf("present = %+v; want the row with a site alone", got)
	}
	if got := present([]Finding{{Type: Fact, Name: "x", Value: " \t"}}); len(got) != 0 {
		t.Errorf("a value of spaces was kept: %+v", got)
	}
	// socialscan: a result that names no platform is not one this parser knows.
	if _, _, err := parseSocialscan(Email, []byte(`{"a": [{"available":"False","valid":"True","success":"True"}]}`)); err == nil {
		t.Error("a socialscan result with no platform should be a format change")
	}
	// theHarvester: blank entries are skipped.
	if got, _, _ := parseHarvester([]byte(`{"hosts":[],"emails":[" "],"ips":["", "192.0.2.9"]}`)); len(got) != 1 || got[0].Value != "192.0.2.9" {
		t.Errorf("theHarvester with blank entries = %+v", got)
	}
}

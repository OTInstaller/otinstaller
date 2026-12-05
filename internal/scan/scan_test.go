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
		{Username, "@John_Doe"}:        "John_Doe",
		{Email, " a.b@example.co.uk "}: "a.b@example.co.uk",
		{Domain, "Example.COM."}:       "example.com",
		{Phone, "+1 (415) 555-0100"}:   "+14155550100",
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
		{"ip", "192.0.2.1"},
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
	if names(def) != "subfinder,theharvester" {
		t.Errorf("default domain tools = %s; dnstwist must be opt-in", names(def))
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
	run := func(ctx context.Context, tool string, _ []string, dir string) ([]byte, []byte, error) {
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
	run := func(ctx context.Context, _ string, _ []string, _ string) ([]byte, []byte, error) {
		cancel()
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	rep := Run(ctx, Domain, "example.com", []*Adapter{ad}, run, time.Minute, nil)
	if rep.Tools[0].Status != Cancelled {
		t.Errorf("status = %q; want cancelled", rep.Tools[0].Status)
	}
}

// Package scan runs several OSINT tools against one target and merges
// what they report into a single list of findings.
package scan

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Target kinds.
const (
	Username  = "username"
	Email     = "email"
	Domain    = "domain"
	Phone     = "phone"
	IPAddress = "ip"
	URL       = "url"
)

// Kinds lists the target kinds in display order.
var Kinds = []string{Username, Email, Domain, Phone, IPAddress, URL}

var nouns = map[string]string{
	Username: "a username", Email: "an email address", Domain: "a domain", Phone: "a phone number",
	IPAddress: "an IP address", URL: "a URL",
}

// Noun names a kind in a sentence: "an IP address" for "ip".
func Noun(kind string) string {
	if n, ok := nouns[kind]; ok {
		return n
	}
	return "a " + kind
}

// IsKind reports whether s names a target kind.
func IsKind(s string) bool { return contains(Kinds, s) }

// Finding types.
const (
	Account      = "account"      // a profile URL for a username
	Registration = "registration" // a site an email address is registered on
	// Fact is one named detail about the target: the country of an IP
	// address, a page's title, a domain's DMARC policy.
	Fact       = "fact"
	Technology = "technology" // software a site runs
	DNSRecord  = "dns_record" // Name is the record type
	Hostname   = "hostname"   // a host name tied to the target that is not its subdomain
	Subdomain  = "subdomain"
	EmailAddr  = "email"
	IP         = "ip"
	Lookalike  = "lookalike" // a registered look-alike domain
	PhoneInfo  = "phone_info"
	SearchLink = "search_link" // a prepared search-engine query
)

// Types lists the finding types in the order reports show them.
var Types = []string{Account, Registration, Fact, Technology, DNSRecord, Hostname, Subdomain, EmailAddr, IP, Lookalike, PhoneInfo, SearchLink}

var typeTitles = map[string]string{
	Account: "Accounts", Registration: "Registered on", Fact: "Details", Technology: "Technologies",
	DNSRecord: "DNS records", Hostname: "Host names", Subdomain: "Subdomains", EmailAddr: "Email addresses",
	IP: "IP addresses", Lookalike: "Registered look-alike domains", PhoneInfo: "Number details",
	SearchLink: "Prepared web searches",
}

// Title is the heading a finding type is listed under.
func Title(typ string) string {
	if t, ok := typeTitles[typ]; ok {
		return t
	}
	return typ
}

// Finding is one fact a tool reported, in a shape shared by every tool.
type Finding struct {
	Type string `json:"type"`
	// Name labels the finding: the site for an account, the field for
	// phone information.
	Name  string `json:"name,omitempty"`
	Value string `json:"value"`
	// Sources are the tools that reported it.
	Sources []string          `json:"sources"`
	Details map[string]string `json:"details,omitempty"`
}

// Tool run statuses.
const (
	OK        = "ok"
	Failed    = "failed"
	TimedOut  = "timeout"
	Cancelled = "cancelled"
	Skipped   = "skipped"
)

// ToolResult says how one tool's run went.
type ToolResult struct {
	Tool       string `json:"tool"`
	Status     string `json:"status"`
	Findings   int    `json:"findings"`
	DurationMS int64  `json:"duration_ms"`
	// Unreadable is true if the tool ran but its results were not in the
	// form ot knows: the sign that the tool changed its output.
	Unreadable bool `json:"unreadable,omitempty"`
	// Note qualifies an otherwise successful run, such as rate limiting.
	Note  string `json:"note,omitempty"`
	Error string `json:"error,omitempty"`
	// Kind is one word for why the tool failed, and Err what its run ended
	// with. They are for ot's own use report and are not saved.
	Kind string `json:"-"`
	Err  error  `json:"-"`
}

// Report is the result of a scan.
type Report struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
	// Parent is the scan whose finding led to this one, when the target
	// was not asked for but followed from another (`ot scan --pivot`).
	Parent *Ref `json:"parent,omitempty"`
	// Proxied is true if the tools were sent through a proxy. Fewer tools
	// can run that way, so such a scan may hold less than a direct one.
	Proxied   bool         `json:"proxied,omitempty"`
	StartedAt time.Time    `json:"started_at"`
	Tools     []ToolResult `json:"tools"`
	Findings  []Finding    `json:"findings"`
}

// Runner executes an installed tool in dir, feeding it stdin if there is
// any, and returns what it printed.
type Runner func(ctx context.Context, tool string, args []string, dir string, stdin []byte) (stdout, stderr []byte, err error)

var (
	usernameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)
	emailRE    = regexp.MustCompile(`^[A-Za-z0-9_][^@\s]*@[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$`)
	domainRE   = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]*[a-z0-9]$`)
	phoneRE    = regexp.MustCompile(`^\+[0-9]{6,15}$`)
)

// Normalize validates a target and returns the form handed to the tools.
// The checks also guarantee a target can never be read as a command-line
// flag by the tool it is passed to.
func Normalize(kind, target string) (string, error) {
	target = strings.TrimSpace(target)
	switch kind {
	case Username:
		target = strings.TrimPrefix(target, "@")
		if !usernameRE.MatchString(target) {
			return "", fmt.Errorf("%q is not a username ot can scan: use letters, digits, '.', '_' and '-'", target)
		}
	case Email:
		if !emailRE.MatchString(target) {
			return "", fmt.Errorf("%q is not an email address", target)
		}
	case Domain:
		target = strings.ToLower(strings.TrimSuffix(target, "."))
		if strings.Contains(target, "://") || strings.Contains(target, "/") {
			return "", fmt.Errorf("%q is a URL; pass only the domain, such as example.com", target)
		}
		if !domainRE.MatchString(target) {
			return "", fmt.Errorf("%q is not a domain name", target)
		}
	case Phone:
		target = strings.NewReplacer(" ", "", "-", "", "(", "", ")", "", ".", "").Replace(target)
		if !phoneRE.MatchString(target) {
			return "", fmt.Errorf("%q is not a phone number ot can scan: include the country code, such as +14155550100", target)
		}
	case IPAddress:
		addr, err := netip.ParseAddr(strings.Trim(target, "[]"))
		if err != nil || addr.Zone() != "" {
			return "", fmt.Errorf("%q is not an IP address", target)
		}
		target = addr.Unmap().String()
	case URL:
		u, err := parseURL(target)
		if err != nil {
			return "", err
		}
		target = u.String()
	default:
		return "", fmt.Errorf("unknown target kind %q (use %s)", kind, strings.Join(Kinds, ", "))
	}
	return target, nil
}

// parseURL reads an http or https URL. A bare host such as example.com/path
// is taken to be https.
func parseURL(target string) (*url.URL, error) {
	bad := func() (*url.URL, error) {
		return nil, fmt.Errorf("%q is not a URL ot can scan: use a web address, such as https://example.com/page", target)
	}
	if strings.ContainsAny(target, " \t\r\n\"'<>\\^`{|}") {
		return bad()
	}
	if !strings.Contains(target, "://") {
		target = "https://" + target
	}
	u, err := url.Parse(target)
	if err != nil || u.User != nil || u.Opaque != "" {
		return bad()
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" {
		return bad()
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if _, err := netip.ParseAddr(host); err != nil && !domainRE.MatchString(host) {
		return bad()
	}
	if port := u.Port(); port != "" {
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		host += ":" + port
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	u.Host = host
	u.Fragment, u.RawFragment = "", ""
	return u, nil
}

// Detect works out what kind of target a string is from its form. Some
// strings fit two kinds: john.doe is a domain name and could be a username.
// Detect then picks the first and returns the other as also.
func Detect(target string) (kind, also string, err error) {
	t := strings.TrimSpace(target)
	lower := strings.ToLower(strings.TrimSuffix(t, "."))
	switch {
	case t == "":
		return "", "", errors.New("the target is empty")
	case strings.Contains(t, "://"):
		return URL, "", nil
	case emailRE.MatchString(t):
		return Email, "", nil
	case strings.HasPrefix(t, "+"):
		return Phone, "", nil
	case strings.HasPrefix(t, "@"):
		return Username, "", nil
	}
	if _, err := netip.ParseAddr(strings.Trim(t, "[]")); err == nil {
		return IPAddress, "", nil
	}
	if domainRE.MatchString(lower) {
		// first.last is a domain by its form and a common shape of
		// username. Say so, unless the ending is plainly a domain's.
		if usernameRE.MatchString(t) && strings.Count(lower, ".") == 1 && !knownTLD(lower[strings.LastIndex(lower, ".")+1:]) {
			return Domain, Username, nil
		}
		return Domain, "", nil
	}
	if host, _, ok := strings.Cut(lower, "/"); ok && domainRE.MatchString(host) {
		return URL, "", nil
	}
	if usernameRE.MatchString(t) {
		return Username, "", nil
	}
	return "", "", fmt.Errorf("cannot tell what %q is; name the kind, as in `ot scan username %s` (kinds: %s)", target, target, strings.Join(Kinds, ", "))
}

// commonTLDs are endings nobody would take for the second half of a
// username. The list only decides whether Detect mentions the other
// reading, so it does not need to be complete.
var commonTLDs = map[string]bool{
	"com": true, "org": true, "net": true, "edu": true, "gov": true, "mil": true, "int": true, "info": true, "biz": true,
	"dev": true, "app": true, "xyz": true, "online": true, "site": true, "tech": true, "cloud": true, "shop": true,
	"store": true, "blog": true, "page": true, "example": true, "test": true, "invalid": true, "onion": true,
}

// knownTLD reports whether a domain's last label is a familiar ending:
// one from the list, or two letters, as every country's is.
func knownTLD(label string) bool { return len(label) == 2 || commonTLDs[label] }

// Run executes every adapter's tool at once and merges the findings.
// onDone, if set, is called as each tool finishes.
func Run(ctx context.Context, kind, target string, adapters []*Adapter, run Runner, timeout time.Duration, onDone func(ToolResult)) *Report {
	rep := &Report{Kind: kind, Target: target, StartedAt: time.Now().UTC(), Tools: make([]ToolResult, len(adapters))}
	found := make([][]Finding, len(adapters))
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i, ad := range adapters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, f := runOne(ctx, kind, target, ad, run, timeout)
			rep.Tools[i], found[i] = res, f
			if onDone != nil {
				mu.Lock()
				onDone(res)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	for _, f := range found {
		rep.Findings = append(rep.Findings, f...)
	}
	rep.Findings = Merge(rep.Findings)
	return rep
}

func runOne(ctx context.Context, kind, target string, ad *Adapter, run Runner, timeout time.Duration) (ToolResult, []Finding) {
	res := ToolResult{Tool: ad.Tool}
	start := time.Now()
	finish := func(status, msg string) ToolResult {
		res.Status, res.Error = status, msg
		res.DurationMS = time.Since(start).Milliseconds()
		return res
	}
	// Each tool gets its own directory: several of them write result files
	// into the working directory.
	dir, err := os.MkdirTemp("", "ot-scan-"+ad.Tool+"-")
	if err != nil {
		return finish(Failed, err.Error()), nil
	}
	defer os.RemoveAll(dir)

	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var stdin []byte
	if ad.Stdin != nil {
		stdin = []byte(ad.Stdin(kind, target))
	}
	stdout, stderr, runErr := run(tctx, ad.Tool, ad.Args(kind, target, dir), dir, stdin)
	// Settled now: the time spent reading the results is not the tool's.
	timedOut := errors.Is(tctx.Err(), context.DeadlineExceeded)

	// Parse whatever was produced, even after a timeout or a failure: a
	// tool that was cut short may still have reported something.
	findings, note, parseErr := ad.Parse(kind, target, dir, stdout)
	findings = present(findings)
	for i := range findings {
		findings[i].Sources = []string{ad.Tool}
	}
	res.Findings, res.Note = len(findings), note

	switch {
	case ctx.Err() != nil:
		return finish(Cancelled, ""), findings
	case timedOut:
		return finish(TimedOut, fmt.Sprintf("stopped after %s; raise it with --timeout", timeout)), findings
	case runErr != nil && ad.ExitsNonZero && parseErr == nil:
		// It says so after every run that worked, and its results are whole.
	case runErr != nil && len(findings) == 0:
		res.Kind, res.Err = failureKind(stderr, stdout), runErr
		msg := lastLine(stderr)
		if msg == "" {
			msg = lastLine(stdout)
		}
		if msg == "" {
			return finish(Failed, runErr.Error()), nil
		}
		return finish(Failed, fmt.Sprintf("%s (%v)", msg, runErr)), nil
	case parseErr != nil && len(findings) == 0:
		// The tool ran but its results could not be read. Reporting that
		// as "nothing found" would hide a change in the tool's output.
		res.Unreadable = true
		return finish(Failed, fmt.Sprintf("could not read %s's results: %v", ad.Tool, parseErr)), nil
	}
	return finish(OK, ""), findings
}

// failures are words a failing tool prints and what each means. Most are the
// names of Python exceptions. The first that matches names the failure.
var failures = []struct{ kind, words string }{
	{"module_missing", `ModuleNotFoundError|ImportError`},
	{"encoding", `UnicodeEncodeError|UnicodeDecodeError|UnicodeError`},
	{"tls", `SSLError|SSLCertVerificationError|CERTIFICATE_VERIFY_FAILED|x509:`},
	{"network", `ConnectionError|ConnectError|ConnectTimeout|ReadTimeout|ProxyError|gaierror|ClientConnectorError|dial tcp|no such host|attempting to access data file`},
	{"permission", `PermissionError`},
	{"file_missing", `FileNotFoundError`},
	{"out_of_memory", `MemoryError|out of memory`},
	{"bad_data", `JSONDecodeError`},
	{"arguments", `error: (?:unrecognized arguments|the following arguments|argument )|flag provided but not defined`},
	{"tool_crash", `Traceback \(most recent call last\)|panic: `},
}

var failureRE = func() []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(failures))
	for i, f := range failures {
		out[i] = regexp.MustCompile(f.words)
	}
	return out
}()

// failureKind reads what a tool that failed printed and names the reason in
// a word from the list above, or "" when it cannot tell. What the tool
// printed goes no further.
func failureKind(outputs ...[]byte) string {
	for _, out := range outputs {
		for i, re := range failureRE {
			if re.Match(out) {
				return failures[i].kind
			}
		}
	}
	return ""
}

// present drops the findings that have no value. A tool's output is not
// ours to promise: a row with its main column empty would otherwise become
// a blank line in a report, and a key that merges with every other blank.
func present(findings []Finding) []Finding {
	out := findings[:0]
	for _, f := range findings {
		if strings.TrimSpace(f.Value) != "" {
			out = append(out, f)
		}
	}
	return out
}

var ansiRE = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)")

// lastLine returns the last non-empty line of a tool's output, for use as
// an error message.
func lastLine(out []byte) string {
	lines := strings.Split(ansiRE.ReplaceAllString(string(out), ""), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			if len(l) > 300 {
				l = l[:300] + "…"
			}
			return l
		}
	}
	return ""
}

// typeOrder is the position of each finding type in Types.
var typeOrder = func() map[string]int {
	m := map[string]int{}
	for i, t := range Types {
		m[t] = i
	}
	return m
}()

// Merge combines findings that describe the same thing, so that an account
// two tools both found is listed once with both named as sources.
func Merge(in []Finding) []Finding {
	byKey := map[string]*Finding{}
	var order []string
	for _, f := range in {
		k := key(f)
		got, ok := byKey[k]
		if !ok {
			c := f
			c.Sources = append([]string(nil), f.Sources...)
			c.Details = map[string]string{}
			for dk, dv := range f.Details {
				c.Details[dk] = dv
			}
			byKey[k] = &c
			order = append(order, k)
			continue
		}
		for _, s := range f.Sources {
			if !contains(got.Sources, s) {
				got.Sources = append(got.Sources, s)
			}
		}
		// A site's domain says more than its bare name.
		if f.Type == Registration && !strings.Contains(got.Value, ".") && strings.Contains(f.Value, ".") {
			got.Value = f.Value
		}
		for dk, dv := range f.Details {
			if got.Details[dk] == "" {
				got.Details[dk] = dv
			}
		}
	}
	out := make([]Finding, 0, len(order))
	for _, k := range order {
		f := *byKey[k]
		sort.Strings(f.Sources)
		if len(f.Details) == 0 {
			f.Details = nil
		}
		out = append(out, f)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if typeOrder[a.Type] != typeOrder[b.Type] {
			return typeOrder[a.Type] < typeOrder[b.Type]
		}
		// Findings several tools agree on come first.
		if len(a.Sources) != len(b.Sources) && (a.Type == Account || a.Type == Registration) {
			return len(a.Sources) > len(b.Sources)
		}
		if a.Type == PhoneInfo || a.Type == SearchLink || a.Type == Fact {
			return false // keep the tool's own order
		}
		an, bn := strings.ToLower(a.Name+a.Value), strings.ToLower(b.Name+b.Value)
		return an < bn
	})
	return out
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

// Key identifies what a finding is about, so that the same account, host
// or record can be recognised in another scan.
func Key(f Finding) string { return key(f) }

// key identifies what a finding is about.
func key(f Finding) string {
	switch f.Type {
	case Account:
		return f.Type + "|" + normURL(f.Value)
	case Registration:
		return f.Type + "|" + nonAlnum.ReplaceAllString(strings.ToLower(f.Name), "")
	case PhoneInfo:
		return f.Type + "|" + f.Details["scanner"] + "|" + f.Name + "|" + f.Value
	case SearchLink:
		return f.Type + "|" + f.Value
	case Fact, DNSRecord:
		// Two tools naming the same value for a field agree; different
		// values for it stay apart, so a disagreement is visible.
		return f.Type + "|" + strings.ToLower(f.Name) + "|" + strings.ToLower(f.Value)
	}
	return f.Type + "|" + strings.ToLower(f.Value)
}

// normURL reduces a profile URL to host and path, so that
// https://www.github.com/x and https://github.com/x/ compare equal.
func normURL(u string) string {
	u = strings.ToLower(strings.TrimSpace(u))
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	u = strings.TrimPrefix(u, "www.")
	return strings.TrimRight(u, "/")
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

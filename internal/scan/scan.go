// Package scan runs several OSINT tools against one target and merges
// what they report into a single list of findings.
package scan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Target kinds.
const (
	Username = "username"
	Email    = "email"
	Domain   = "domain"
	Phone    = "phone"
)

// Kinds lists the target kinds in display order.
var Kinds = []string{Username, Email, Domain, Phone}

// Finding types.
const (
	Account      = "account"      // a profile URL for a username
	Registration = "registration" // a site an email address is registered on
	Subdomain    = "subdomain"
	EmailAddr    = "email"
	IP           = "ip"
	Lookalike    = "lookalike" // a registered look-alike domain
	PhoneInfo    = "phone_info"
	SearchLink   = "search_link" // a prepared search-engine query
)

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
	// Note qualifies an otherwise successful run, such as rate limiting.
	Note  string `json:"note,omitempty"`
	Error string `json:"error,omitempty"`
}

// Report is the result of a scan.
type Report struct {
	Kind      string       `json:"kind"`
	Target    string       `json:"target"`
	StartedAt time.Time    `json:"started_at"`
	Tools     []ToolResult `json:"tools"`
	Findings  []Finding    `json:"findings"`
}

// Runner executes an installed tool in dir and returns what it printed.
type Runner func(ctx context.Context, tool string, args []string, dir string) (stdout, stderr []byte, err error)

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
	default:
		return "", fmt.Errorf("unknown target kind %q (use %s)", kind, strings.Join(Kinds, ", "))
	}
	return target, nil
}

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
	stdout, stderr, runErr := run(tctx, ad.Tool, ad.Args(kind, target, dir), dir)

	// Parse whatever was produced, even after a timeout or a failure: a
	// tool that was cut short may still have reported something.
	findings, note, parseErr := ad.Parse(kind, target, dir, stdout)
	for i := range findings {
		findings[i].Sources = []string{ad.Tool}
	}
	res.Findings, res.Note = len(findings), note

	switch {
	case ctx.Err() != nil:
		return finish(Cancelled, ""), findings
	case errors.Is(tctx.Err(), context.DeadlineExceeded):
		return finish(TimedOut, fmt.Sprintf("stopped after %s; raise it with --timeout", timeout)), findings
	case runErr != nil && len(findings) == 0:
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
		return finish(Failed, fmt.Sprintf("could not read %s's results: %v", ad.Tool, parseErr)), nil
	}
	return finish(OK, ""), findings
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

// typeOrder is the order finding types are listed in.
var typeOrder = map[string]int{
	Account: 0, Registration: 1, Subdomain: 2, EmailAddr: 3, IP: 4, Lookalike: 5, PhoneInfo: 6, SearchLink: 7,
}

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
		if a.Type == PhoneInfo || a.Type == SearchLink {
			return false // keep the tool's own order
		}
		an, bn := strings.ToLower(a.Name+a.Value), strings.ToLower(b.Name+b.Value)
		return an < bn
	})
	return out
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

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

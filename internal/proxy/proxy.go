// Package proxy sends the tools ot runs through a proxy, such as Tor.
//
// Tools do not agree on how they take a proxy. Some read HTTPS_PROXY, some
// need an option, some ignore both, and some obey for part of their traffic
// only. So ot starts a tool through a proxy only if it has a Rule saying how,
// and each rule was checked by running the tool against a proxy that logs
// what it is asked for and against one that refuses everything.
//
// A proxy carries a tool's connections. It does not hide the name lookups a
// tool makes itself before connecting; see Rule.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// Kinds of proxy, as a Rule names them.
const (
	HTTP   = "http"
	SOCKS5 = "socks5"
)

// Setting is the proxy a run goes through.
type Setting struct {
	u *url.URL
}

// Parse reads a proxy address such as socks5h://127.0.0.1:9050 or
// http://user:password@proxy.example:8080.
func Parse(raw string) (*Setting, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%q is not a proxy address: write it as socks5h://127.0.0.1:9050 or http://127.0.0.1:8080", redact(raw))
	}
	u.Scheme = strings.ToLower(u.Scheme)
	switch u.Scheme {
	case "http", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("a proxy address starts with http://, socks5:// or socks5h://, not %s://", u.Scheme)
	}
	if u.Hostname() == "" || u.Port() == "" {
		return nil, fmt.Errorf("the proxy address %q needs a host and a port, as in %s://127.0.0.1:9050", redact(raw), u.Scheme)
	}
	if strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("the proxy address %q has more after the port than a proxy takes", redact(raw))
	}
	u.Path = ""
	return &Setting{u}, nil
}

// redact removes a password from an address that may not parse.
func redact(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Redacted()
	}
	if i := strings.LastIndex(raw, "@"); i >= 0 {
		return "..." + raw[i:]
	}
	return raw
}

// URL is the address in the form tools take it. It holds the password, if
// there is one, so it is not for messages.
func (s *Setting) URL() string { return s.u.String() }

// String is the address without its password.
func (s *Setting) String() string { return s.u.Redacted() }

// Addr is the host and port to connect to.
func (s *Setting) Addr() string { return s.u.Host }

// Kind is HTTP or SOCKS5.
func (s *Setting) Kind() string {
	if s.u.Scheme == "http" {
		return HTTP
	}
	return SOCKS5
}

// Check connects to the proxy and hangs up. A run that asked for a proxy must
// not start without one, so the caller stops when this fails.
func (s *Setting) Check(ctx context.Context) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "tcp", s.Addr())
	if err != nil {
		return fmt.Errorf("the proxy at %s does not answer, so nothing was started: %w", s.Addr(), err)
	}
	return c.Close()
}

// torPorts are where Tor listens: the service, then Tor Browser.
var torPorts = []string{"9050", "9150"}

// Tor returns the Setting for the Tor that is running on this machine. Names
// are looked up by Tor (socks5h), wherever the tool allows it.
func Tor(ctx context.Context) (*Setting, error) {
	for _, port := range torPorts {
		s, err := Parse("socks5h://127.0.0.1:" + port)
		if err != nil {
			return nil, err
		}
		if s.Check(ctx) == nil {
			return s, nil
		}
	}
	return nil, errors.New("Tor is not running on this machine: nothing answers on 127.0.0.1:9050 (the Tor service) or 127.0.0.1:9150 (Tor Browser). Start one of them, or name a proxy with --proxy")
}

// Rule says how one tool is sent through a proxy.
type Rule struct {
	// Flag is the option that takes the proxy's address.
	Flag string
	// Env is true if the tool also obeys HTTPS_PROXY and its relatives.
	// Without it they are kept from the tool: a tool given a proxy both
	// ways may try to reach the proxy through itself.
	Env bool
	// Kinds are the kinds of proxy the tool works with.
	Kinds []string
	// Args are added to the command line, for example to switch off a
	// source that connects without the proxy.
	Args []string
	// LocalDNS is true if the tool looks names up itself and gives the
	// proxy an address, whatever the proxy's scheme. The lookup then goes
	// to the machine's own resolver.
	LocalDNS bool
	// No is why the tool cannot be sent through a proxy.
	No string
}

// rules were each checked against the version the registry pins, with a proxy
// that logs its requests and one that refuses them: with the first the tool
// must work and the log must show its traffic, with the second it must find
// nothing. A tool with no rule has not been checked.
var rules = map[string]Rule{
	// Usernames and email addresses.
	"sherlock": {Flag: "--proxy", Env: true, Kinds: []string{HTTP, SOCKS5}},
	// Given the proxy both ways, maigret asks the proxy for the proxy. Its
	// own database update does not use --proxy, so it is switched off.
	"maigret": {Flag: "--proxy", Kinds: []string{HTTP, SOCKS5}, Args: []string{"--no-autoupdate"}},
	// holehe's HTTP library needs the socksio package for SOCKS, which the
	// manifest adds. A copy installed before it did stops with an error
	// that names the package; `ot install holehe --force` adds it.
	"holehe":     {Env: true, Kinds: []string{HTTP, SOCKS5}},
	"socialscan": {No: "it takes proxies only from a list in a file, and ignores the usual settings"},

	// Domains.
	// The crt.sh source talks to crt.sh's database directly, not over HTTP.
	"subfinder":    {Flag: "-proxy", Env: true, Kinds: []string{HTTP, SOCKS5}, Args: []string{"-es", "crtsh"}},
	"dnsx":         {Flag: "-proxy", Env: true, Kinds: []string{SOCKS5}},
	"theharvester": {No: "it reads proxies from its own proxies.yaml, and ignores the usual settings"},
	"dnstwist":     {No: "it looks names up over DNS, which it does not send through a proxy"},
	"checkdmarc":   {No: "it looks names up over DNS, which it does not send through a proxy"},

	// IP addresses and URLs.
	"ipinfo":  {Env: true, Kinds: []string{HTTP, SOCKS5}},
	"httpx":   {Flag: "-proxy", Env: true, Kinds: []string{HTTP, SOCKS5}},
	"tlsx":    {Flag: "-proxy", Env: true, Kinds: []string{SOCKS5}, LocalDNS: true},
	"wafw00f": {Flag: "-p", Env: true, Kinds: []string{HTTP, SOCKS5}},

	"phoneinfoga": {No: "it has no proxy setting, and ignores the usual ones"},
}

// RuleFor returns the rule for a tool, if it has been checked.
func RuleFor(tool string) (Rule, bool) {
	r, ok := rules[tool]
	return r, ok
}

// Why says why tool cannot run through s, or "" if it can.
func (s *Setting) Why(tool string) string {
	r, ok := rules[tool]
	switch {
	case !ok:
		return "ot has not checked that it sends its traffic through a proxy"
	case r.No != "":
		return r.No
	}
	for _, k := range r.Kinds {
		if k == s.Kind() {
			return ""
		}
	}
	return fmt.Sprintf("it works with %s proxies only, and this one is %s", list(r.Kinds), name(s.Kind()))
}

func name(kind string) string {
	if kind == HTTP {
		return "HTTP"
	}
	return "SOCKS5"
}

func list(kinds []string) string {
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = name(k)
	}
	return strings.Join(names, " and ")
}

// Args returns the tool's arguments with what sends it through s added. The
// caller has checked Why. If the arguments already name a proxy, with the
// tool's own option, they are left to say which.
func (s *Setting) Args(tool string, args []string) []string {
	r := rules[tool]
	out := append([]string(nil), args...)
	if r.Flag != "" && !has(args, r.Flag) {
		out = append(out, r.Flag, s.URL())
	}
	return append(out, r.Args...)
}

func has(args []string, flag string) bool {
	for _, a := range args {
		if a == flag || strings.HasPrefix(a, flag+"=") {
			return true
		}
	}
	return false
}

// vars are the environment variables programs read a proxy from.
var vars = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"}

// Environ returns the environment for tool: base without any proxy settings
// of its own, and with s where the tool reads them. NO_PROXY is always
// removed, since it names hosts to reach without the proxy.
func (s *Setting) Environ(tool string, base []string) []string {
	out := make([]string, 0, len(base)+6)
	for _, kv := range base {
		key, _, _ := strings.Cut(kv, "=")
		if !isVar(key) {
			out = append(out, kv)
		}
	}
	if rules[tool].Env {
		for _, v := range vars[:3] {
			out = append(out, v+"="+s.URL(), strings.ToLower(v)+"="+s.URL())
		}
	}
	return out
}

func isVar(key string) bool {
	for _, v := range vars {
		if strings.EqualFold(key, v) {
			return true
		}
	}
	return false
}

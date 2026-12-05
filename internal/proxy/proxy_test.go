package proxy

import (
	"context"
	"net"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for raw, want := range map[string]string{
		"socks5h://127.0.0.1:9050":         "socks5h://127.0.0.1:9050",
		" SOCKS5://127.0.0.1:1080/ ":       "socks5://127.0.0.1:1080",
		"http://proxy.example:8080":        "http://proxy.example:8080",
		"http://user:secret@10.0.0.1:3128": "http://user:secret@10.0.0.1:3128",
		"socks5://[::1]:9050":              "socks5://[::1]:9050",
	} {
		s, err := Parse(raw)
		if err != nil {
			t.Errorf("Parse(%q): %v", raw, err)
			continue
		}
		if s.URL() != want {
			t.Errorf("Parse(%q).URL() = %q; want %q", raw, s.URL(), want)
		}
	}
	for _, raw := range []string{
		"", "127.0.0.1:9050", "tor", "https://proxy.example:443", "ftp://127.0.0.1:21",
		"socks5://127.0.0.1", "http://:8080", "http://proxy.example:8080/path", "http://proxy.example:8080?x=1",
		"socks4://127.0.0.1:1080", "http://a b:1",
	} {
		if s, err := Parse(raw); err == nil {
			t.Errorf("Parse(%q) = %s; want an error", raw, s)
		}
	}
}

// A password is for the tool, never for a message or a report.
func TestPasswordStaysOutOfMessages(t *testing.T) {
	s, err := Parse("http://user:secret@10.0.0.1:3128")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.String(), "secret") {
		t.Errorf("String() = %q", s)
	}
	if why := s.Why("dnsx"); strings.Contains(why, "secret") {
		t.Errorf("Why = %q", why)
	}
	if _, err := Parse("http://user:secret@10.0.0.1"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("Parse error = %v; want one without the password", err)
	}
	if got := redact("::user:secret@host"); strings.Contains(got, "secret") {
		t.Errorf("redact = %q", got)
	}
}

func TestKind(t *testing.T) {
	for raw, want := range map[string]string{
		"http://127.0.0.1:8080": HTTP, "socks5://127.0.0.1:9050": SOCKS5, "socks5h://127.0.0.1:9050": SOCKS5,
	} {
		s, _ := Parse(raw)
		if s.Kind() != want {
			t.Errorf("%s is %s; want %s", raw, s.Kind(), want)
		}
	}
}

func TestRulesAreWhole(t *testing.T) {
	for tool, r := range rules {
		switch {
		case r.No != "":
			if r.Flag != "" || r.Env || len(r.Kinds) > 0 || len(r.Args) > 0 {
				t.Errorf("%s cannot be proxied, and also says how", tool)
			}
			if strings.HasSuffix(r.No, ".") || !strings.HasPrefix(r.No, "it ") {
				t.Errorf("%s: the reason %q should read on from \"because\", with no full stop", tool, r.No)
			}
		case r.Flag == "" && !r.Env:
			t.Errorf("%s has no way to take a proxy", tool)
		case len(r.Kinds) == 0:
			t.Errorf("%s names no kind of proxy", tool)
		}
		if r.Flag != "" && !strings.HasPrefix(r.Flag, "-") {
			t.Errorf("%s: the option %q does not start with a dash", tool, r.Flag)
		}
		for _, k := range r.Kinds {
			if k != HTTP && k != SOCKS5 {
				t.Errorf("%s: unknown kind of proxy %q", tool, k)
			}
		}
	}
}

func TestWhy(t *testing.T) {
	tor, _ := Parse("socks5h://127.0.0.1:9050")
	web, _ := Parse("http://127.0.0.1:8080")
	for _, c := range []struct {
		s    *Setting
		tool string
		ok   bool
		says string
	}{
		{tor, "sherlock", true, ""},
		{web, "sherlock", true, ""},
		{tor, "holehe", true, ""},
		{tor, "socialscan", false, "list in a file"},
		{web, "tlsx", false, "SOCKS5 proxies only, and this one is HTTP"},
		{tor, "dnstwist", false, "DNS"},
		// A tool nobody has checked is not trusted to obey.
		{tor, "nmap", false, "has not checked"},
		{tor, "", false, "has not checked"},
	} {
		why := c.s.Why(c.tool)
		if (why == "") != c.ok || !strings.Contains(why, c.says) {
			t.Errorf("Why(%s, %q) = %q; ok=%v containing %q", c.s, c.tool, why, c.ok, c.says)
		}
	}
}

func TestArgs(t *testing.T) {
	tor, _ := Parse("socks5h://127.0.0.1:9050")
	join := func(a []string) string { return strings.Join(a, " ") }

	in := []string{"-d", "example.com"}
	if got, want := join(tor.Args("subfinder", in)), "-d example.com -proxy socks5h://127.0.0.1:9050 -es crtsh"; got != want {
		t.Errorf("subfinder: %q; want %q", got, want)
	}
	if join(in) != "-d example.com" {
		t.Errorf("Args changed its input: %q", in)
	}
	// Told only through its environment.
	if got := join(tor.Args("ipinfo", []string{"1.1.1.1"})); got != "1.1.1.1" {
		t.Errorf("ipinfo: %q", got)
	}
	// A proxy the arguments already name is the caller's choice; the rest
	// of the rule still applies.
	for _, own := range [][]string{{"johndoe", "--proxy", "http://10.0.0.1:1"}, {"johndoe", "--proxy=http://10.0.0.1:1"}} {
		got := join(tor.Args("maigret", own))
		if strings.Contains(got, "9050") || !strings.HasSuffix(got, " --no-autoupdate") {
			t.Errorf("maigret with its own proxy: %q", got)
		}
	}
}

func TestEnviron(t *testing.T) {
	tor, _ := Parse("socks5h://127.0.0.1:9050")
	base := []string{"PATH=/bin", "HTTPS_PROXY=http://old:1", "no_proxy=example.com", "All_Proxy=http://old:2", "HTTP_PROXY_NOTE=kept"}

	get := func(env []string, key string) (string, bool) {
		for _, kv := range env {
			if k, v, _ := strings.Cut(kv, "="); k == key {
				return v, true
			}
		}
		return "", false
	}
	env := tor.Environ("sherlock", base)
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		if v, _ := get(env, key); v != "socks5h://127.0.0.1:9050" {
			t.Errorf("%s = %q", key, v)
		}
	}
	for _, key := range []string{"no_proxy", "NO_PROXY", "All_Proxy"} {
		if v, ok := get(env, key); ok {
			t.Errorf("%s=%s was passed on; it would send traffic around the proxy", key, v)
		}
	}
	if v, _ := get(env, "PATH"); v != "/bin" {
		t.Error("PATH was dropped")
	}
	if _, ok := get(env, "HTTP_PROXY_NOTE"); !ok {
		t.Error("a variable that only starts like a proxy setting was dropped")
	}

	// maigret takes the proxy as an option only, so even the proxy the
	// user's own shell names is kept from it.
	for _, kv := range tor.Environ("maigret", base) {
		if key, _, _ := strings.Cut(kv, "="); isVar(key) {
			t.Errorf("maigret was given %s", kv)
		}
	}
}

func TestCheckAndTor(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	up, _ := Parse("socks5h://127.0.0.1:" + port)
	if err := up.Check(context.Background()); err != nil {
		t.Errorf("Check of a listening proxy: %v", err)
	}

	old := torPorts
	defer func() { torPorts = old }()
	torPorts = []string{port}
	s, err := Tor(context.Background())
	if err != nil || s.URL() != "socks5h://127.0.0.1:"+port {
		t.Errorf("Tor() = %v, %v", s, err)
	}

	l.Close()
	if err := up.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "nothing was started") {
		t.Errorf("Check of a proxy that is gone = %v", err)
	}
	if _, err := Tor(context.Background()); err == nil {
		t.Error("Tor() found a Tor that is not running")
	}
}

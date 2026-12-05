package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/proxy"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/scan"
)

func setting(t *testing.T, raw string) *proxy.Setting {
	t.Helper()
	s, err := proxy.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// listening returns the port of something that accepts connections, as a
// proxy would.
func listening(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}

func TestUseProxy(t *testing.T) {
	port := listening(t)
	up := "socks5h://127.0.0.1:" + port
	dead := "socks5h://127.0.0.1:1"

	cases := []struct {
		name string
		env  string
		args []string
		want string // the proxy in use, "" for none
		fail string // part of the error
	}{
		{name: "nothing asked", want: ""},
		{name: "the option", args: []string{"--proxy", up}, want: up},
		{name: "the environment", env: up, want: up},
		{name: "the option over the environment", env: dead, args: []string{"--proxy", up}, want: up},
		{name: "an empty option turns the environment off", env: up, args: []string{"--proxy="}, want: ""},
		{name: "a proxy that is not there", args: []string{"--proxy", dead}, fail: "does not answer"},
		{name: "a proxy that is not there, from the environment", env: dead, fail: "does not answer"},
		{name: "not an address", args: []string{"--proxy", "127.0.0.1:9050"}, fail: "proxy address"},
		{name: "both", args: []string{"--proxy", up, "--tor"}, fail: "use one"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(proxyEnv, c.env)
			a := &app{}
			cmd := &cobra.Command{Use: "x", RunE: func(cmd *cobra.Command, _ []string) error { return a.useProxy(cmd) }}
			proxyFlags(cmd)
			cmd.SetArgs(c.args)
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			err := cmd.ExecuteContext(context.Background())
			switch {
			case c.fail != "":
				if err == nil || !strings.Contains(err.Error(), c.fail) {
					t.Errorf("error = %v; want one about %q", err, c.fail)
				}
			case err != nil:
				t.Error(err)
			case c.want == "" && a.proxy != nil:
				t.Errorf("proxy = %s; want none", a.proxy)
			case c.want != "" && (a.proxy == nil || a.proxy.URL() != c.want):
				t.Errorf("proxy = %v; want %s", a.proxy, c.want)
			}
		})
	}
}

// With a proxy, a scan keeps the tools known to obey it and says why it
// leaves each of the others out. It does not offer to install a tool it
// would then leave out.
func TestScanLeavesOutToolsThatWouldGoAroundTheProxy(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	for _, name := range []string{"subfinder", "dnsx", "checkdmarc"} {
		installed(t, a, name, registry.GitHub)
	}
	adapters, err := scan.For(scan.Domain, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := func(ads []*scan.Adapter) string {
		var out []string
		for _, ad := range ads {
			out = append(out, ad.Tool)
		}
		return strings.Join(out, " ")
	}

	a.proxy = setting(t, "socks5h://127.0.0.1:9050")
	ready, missing, unusable := a.usable(adapters)
	if got := names(ready); got != "subfinder dnsx" {
		t.Errorf("through Tor, ready = %q; want subfinder and dnsx", got)
	}
	if len(missing) != 0 {
		t.Errorf("missing = %v; theharvester is not installed, and would be left out anyway", missing)
	}
	for _, tool := range []string{"checkdmarc", "theharvester"} {
		if !strings.Contains(unusable[tool], "would not go through the proxy") {
			t.Errorf("%s: %q", tool, unusable[tool])
		}
	}

	// dnsx speaks SOCKS5 only.
	a.proxy = setting(t, "http://127.0.0.1:8080")
	ready, _, unusable = a.usable(adapters)
	if got := names(ready); got != "subfinder" || !strings.Contains(unusable["dnsx"], "SOCKS5 proxies only") {
		t.Errorf("through an HTTP proxy, ready = %q and dnsx: %q", got, unusable["dnsx"])
	}

	// Without a proxy nothing changes.
	a.proxy = nil
	if ready, missing, unusable = a.usable(adapters); names(ready) != "subfinder dnsx checkdmarc" || len(missing) != 1 || len(unusable) != 0 {
		t.Errorf("direct: ready = %q, missing = %v, unusable = %v", names(ready), missing, unusable)
	}
}

func TestProxyLeavesOutDockerInstalls(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	installed(t, a, "httpx", registry.Docker)
	a.proxy = setting(t, "socks5h://127.0.0.1:9050")
	if why := a.proxyBlock("httpx"); !strings.Contains(why, "Docker") {
		t.Errorf("proxyBlock = %q", why)
	}
	a.proxy = nil
	if why := a.proxyBlock("httpx"); why != "" {
		t.Errorf("without a proxy, proxyBlock = %q", why)
	}
}

// The tool is the test binary: it prints the arguments and the proxy
// settings it was started with.
func TestEchoTool(t *testing.T) {
	if os.Getenv("OT_TEST_ECHO_TOOL") == "" {
		t.Skip("only run as a child of the proxy tests")
	}
	out := map[string]any{"args": flagArgs(os.Args)}
	for _, key := range []string{"HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"} {
		if v, ok := os.LookupEnv(key); ok {
			out[key] = v
		}
	}
	data, _ := json.Marshal(out)
	fmt.Println("ECHO " + string(data))
	os.Exit(0)
}

// flagArgs returns what follows "--".
func flagArgs(args []string) []string {
	for i, a := range args {
		if a == "--" {
			return args[i+1:]
		}
	}
	return nil
}

func TestRunnerSendsAToolThroughTheProxy(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	for _, name := range []string{"subfinder", "maigret", "checkdmarc"} {
		installed(t, a, name, registry.GitHub)
		inst := a.st.Get(name)
		inst.Bin = exe
		if err := a.st.Put(inst); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("OT_TEST_ECHO_TOOL", "1")
	// What the user's own shell says must not reach a tool either way.
	t.Setenv("NO_PROXY", "example.com")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")

	a.proxy = setting(t, "socks5h://127.0.0.1:9050")
	runner, err := a.scanRunner(nil)
	if err != nil {
		t.Fatal(err)
	}
	echo := func(tool string) (map[string]any, error) {
		stdout, stderr, err := runner(context.Background(), tool, []string{"-test.run=TestEchoTool", "--", "target"}, "", nil)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", err, stderr)
		}
		for _, line := range strings.Split(string(stdout), "\n") {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "ECHO "); ok {
				var out map[string]any
				return out, json.Unmarshal([]byte(rest), &out)
			}
		}
		return nil, fmt.Errorf("no echo in %q", stdout)
	}
	args := func(out map[string]any) string {
		var parts []string
		for _, v := range out["args"].([]any) {
			parts = append(parts, v.(string))
		}
		return strings.Join(parts, " ")
	}

	out, err := echo("subfinder")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := args(out), "target -proxy socks5h://127.0.0.1:9050 -es crtsh"; got != want {
		t.Errorf("subfinder ran with %q; want %q", got, want)
	}
	if out["HTTPS_PROXY"] != "socks5h://127.0.0.1:9050" || out["ALL_PROXY"] != "socks5h://127.0.0.1:9050" {
		t.Errorf("subfinder's environment: %v", out)
	}
	if _, ok := out["NO_PROXY"]; ok {
		t.Error("NO_PROXY reached the tool")
	}

	// maigret gets the option and no environment, not even the shell's.
	if out, err = echo("maigret"); err != nil {
		t.Fatal(err)
	}
	if got, want := args(out), "target --proxy socks5h://127.0.0.1:9050 --no-autoupdate"; got != want {
		t.Errorf("maigret ran with %q; want %q", got, want)
	}
	if v, ok := out["HTTPS_PROXY"]; ok {
		t.Errorf("maigret was given HTTPS_PROXY=%v", v)
	}

	// A tool that would connect directly is not started at all.
	if _, err := echo("checkdmarc"); err == nil || !strings.Contains(err.Error(), "was not started") {
		t.Errorf("checkdmarc through a proxy: %v; want a refusal", err)
	}

	// Without a proxy the tool sees the arguments and the shell's settings unchanged.
	a.proxy = nil
	if runner, err = a.scanRunner(nil); err != nil {
		t.Fatal(err)
	}
	if out, err = echo("subfinder"); err != nil {
		t.Fatal(err)
	}
	if args(out) != "target" || out["HTTPS_PROXY"] != "http://127.0.0.1:1" || out["NO_PROXY"] != "example.com" {
		t.Errorf("direct run: %v", out)
	}
}

func TestMCPRefusesToolsThatWouldGoAroundTheProxy(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	for _, name := range []string{"checkdmarc", "dnsx", "nmap"} {
		installed(t, a, name, registry.GitHub)
	}
	a.proxy = setting(t, "socks5h://user:secret@127.0.0.1:9050")

	var run func(context.Context, json.RawMessage) (string, error)
	for _, tool := range a.mcpTools(true, false) {
		if tool.Name == "run_tool" {
			run = tool.Handler
		}
	}
	for _, name := range []string{"checkdmarc", "nmap"} {
		_, err := run(context.Background(), json.RawMessage(`{"tool":"`+name+`","args":["example.com"]}`))
		if err == nil || !strings.Contains(err.Error(), "would not go through it") {
			t.Errorf("run_tool %s through a proxy: %v; want a refusal", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("the refusal shows the proxy's password: %v", err)
		}
	}

	out, err := scanTool(t, a, true)(`{"target":"example.com","tools":["dnsx","checkdmarc"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if out["proxy"] != "socks5h://user:xxxxx@127.0.0.1:9050" {
		t.Errorf("proxy = %v; want the address without its password", out["proxy"])
	}
	left, _ := out["not_usable"].(map[string]any)
	if why, _ := left["checkdmarc"].(string); !strings.Contains(why, "would not go through the proxy") {
		t.Errorf("not_usable = %v; want checkdmarc with the reason", out["not_usable"])
	}
	if ran, _ := out["tools"].([]any); len(ran) != 1 || ran[0].(map[string]any)["tool"] != "dnsx" {
		t.Errorf("tools that ran = %v; want dnsx alone", out["tools"])
	}
}

// The README says which tools of each kind run through a proxy. It is what
// a user plans a scan by, so it has to match the rules.
func TestReadmeListsTheToolsThatRunThroughAProxy(t *testing.T) {
	data, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Skip(err)
	}
	readme := string(data)
	through := func(kind string, s *proxy.Setting) string {
		var names []string
		for _, ad := range scan.Adapters {
			if ad.Supports(kind) && s.Why(ad.Tool) == "" && !hasFold(names, ad.Tool) {
				names = append(names, ad.Tool)
			}
		}
		if len(names) == 0 {
			return "none"
		}
		return strings.Join(names, ", ")
	}
	socks, web := setting(t, "socks5h://127.0.0.1:9050"), setting(t, "http://127.0.0.1:8080")
	for _, kind := range scan.Kinds {
		row := fmt.Sprintf("| %s | %s | %s |", kind, through(kind, socks), through(kind, web))
		if !strings.Contains(readme, row) {
			t.Errorf("README.md is missing the row %q", row)
		}
	}
}

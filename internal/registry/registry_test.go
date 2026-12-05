package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T) *Registry {
	t.Helper()
	r, err := Load("", nil)
	if err != nil {
		t.Fatalf("built-in manifests do not load: %v", err)
	}
	return r
}

// Every built-in tool must be installable on Linux, and on macOS and
// Windows unless it is listed here, so a manifest that loses a platform by
// accident fails the test.
func TestBuiltinsCoverMainPlatforms(t *testing.T) {
	r := load(t)
	if len(r.All()) < 60 {
		t.Fatalf("expected at least 60 built-in tools, got %d", len(r.All()))
	}
	notOnWindows := map[string]bool{"bbot": true, "naminter": true, "masscan": true, "archivebox": true, "zmap": true}
	// bbot: its blasthttp dependency publishes no macOS build (see bbot.yaml).
	notOnMac := map[string]bool{"bbot": true}
	for _, tool := range r.All() {
		if _, err := tool.MethodFor("linux", "amd64", ""); err != nil {
			t.Errorf("%s: %v", tool.Name, err)
		}
		_, err := tool.MethodFor("darwin", "arm64", "")
		if (err != nil) != notOnMac[tool.Name] {
			t.Errorf("%s: macOS support changed (error: %v); update the manifest or this list", tool.Name, err)
		}
		_, err = tool.MethodFor("windows", "amd64", "")
		if (err != nil) != notOnWindows[tool.Name] {
			t.Errorf("%s: Windows support changed (error: %v); update the manifest or this list", tool.Name, err)
		}
	}
}

func TestMethodFor(t *testing.T) {
	r := load(t)
	sub, _ := r.Get("subfinder")

	m, err := sub.MethodFor("linux", "amd64", "")
	if err != nil || m.Method != GitHub {
		t.Fatalf("default method = %v, %v; want github", m, err)
	}
	// No release build for this platform: fall through to Docker.
	m, err = sub.MethodFor("linux", "riscv64", "")
	if err != nil || m.Method != Docker {
		t.Fatalf("fallback method = %v, %v; want docker", m, err)
	}
	if m, err = sub.MethodFor("linux", "amd64", Docker); err != nil || m.Method != Docker {
		t.Fatalf("explicit method = %v, %v; want docker", m, err)
	}
	if _, err = sub.MethodFor("linux", "amd64", UV); err == nil {
		t.Fatal("asking for a method the tool lacks should fail")
	}
	if _, err = sub.MethodFor("linux", "riscv64", GitHub); err == nil {
		t.Fatal("asking for github on a platform with no asset should fail")
	}
}

func TestSearch(t *testing.T) {
	r := load(t)
	names := func(q string) []string {
		var out []string
		for _, tool := range r.Search(q) {
			out = append(out, tool.Name)
		}
		return out
	}
	if got := names("sherlock"); len(got) == 0 || got[0] != "sherlock" {
		t.Errorf("search sherlock = %v; want sherlock first", got)
	}
	got := strings.Join(names("email"), ",")
	for _, want := range []string{"holehe", "ghunt", "socialscan"} {
		if !strings.Contains(got, want) {
			t.Errorf("search email = %s; missing %s", got, want)
		}
	}
	// Every word has to match.
	if got := names("secrets git"); len(got) != 2 {
		t.Errorf("search 'secrets git' = %v; want gitleaks and trufflehog", got)
	}
	if got := names("zzzz"); len(got) != 0 {
		t.Errorf("search zzzz = %v; want nothing", got)
	}
}

func TestSuggest(t *testing.T) {
	r := load(t)
	if got := r.Suggest("sherlok"); len(got) == 0 || got[0] != "sherlock" {
		t.Errorf("Suggest(sherlok) = %v; want sherlock", got)
	}
	if got := r.Suggest("qqqqqqqqqqqq"); len(got) != 0 {
		t.Errorf("Suggest(nonsense) = %v; want none", got)
	}
}

func TestParseRejectsBadManifests(t *testing.T) {
	cases := map[string]string{
		"unknown field": "name: x\ndescription: d\nbogus: 1\ninstall:\n  - {method: uv, package: x, version: '1', bin: x}\n",
		"no install":    "name: x\ndescription: d\n",
		"bad name":      "name: Bad Name\ndescription: d\ninstall:\n  - {method: uv, package: x, version: '1', bin: x}\n",
		"bad method":    "name: x\ndescription: d\ninstall:\n  - {method: curl}\n",
		// A release archive with nothing to verify it against is refused.
		"github without checksums": "name: x\ndescription: d\ninstall:\n  - method: github\n    repo: a/b\n    version: '1'\n    bin: x\n    assets: {linux/amd64: x.zip}\n",
	}
	for name, src := range cases {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("%s: Parse accepted an invalid manifest", name)
		}
	}
}

func TestUserManifestOverridesBuiltin(t *testing.T) {
	dir := t.TempDir()
	src := "name: sherlock\ndescription: mine\ninstall:\n  - {method: uv, package: sherlock-project, version: '9.9.9', bin: sherlock}\n"
	if err := os.WriteFile(filepath.Join(dir, "sherlock.yaml"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Load(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool, _ := r.Get("Sherlock") // lookup ignores case
	if tool == nil || tool.Install[0].Version != "9.9.9" {
		t.Fatalf("user manifest did not override the built-in: %+v", tool)
	}
}

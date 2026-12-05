package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/otinstaller/otinstaller/internal/shim"
)

func TestVersionLess(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"2.9.0", "2.10.0", true}, // numeric, not alphabetical
		{"2.10.0", "2.9.0", false},
		{"1.2.3", "1.2.3", false},
		{"1.2", "1.2.1", true},
		{"20250130", "20250611", true},
		{"3.100.1", "3.99.9", false},
		{"system", "1.0", true}, // not comparable: treated as different
		{"abc", "abc", false},
	}
	for _, c := range cases {
		if got := versionLess(c.a, c.b); got != c.want {
			t.Errorf("versionLess(%q, %q) = %v; want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestStripANSI(t *testing.T) {
	if got := stripANSI("[\x1b[34mINF\x1b[0m] Current Version: v1.12.0"); got != "[INF] Current Version: v1.12.0" {
		t.Errorf("stripANSI = %q", got)
	}
}

func TestShimForwardsEveryArgument(t *testing.T) {
	win := shim.Content(`C:\ot\ot.exe`, "nmap", "windows")
	if !strings.Contains(win, `"C:\ot\ot.exe" run nmap -- %*`) {
		t.Errorf("windows shim = %q", win)
	}
	sh := shim.Content("/usr/local/bin/ot", "nmap", "linux")
	if !strings.Contains(sh, `exec "/usr/local/bin/ot" run nmap -- "$@"`) {
		t.Errorf("unix shim = %q", sh)
	}
}

// Some tools print their version and exit with a status other than 0.
func TestProbeAcceptsTheExitStatusAToolIsKnownFor(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The test binary itself plays the tool: it prints a version and exits 1.
	t.Setenv("OT_TEST_FAKE_TOOL", "1")
	args := []string{"-test.run=TestFakeTool"}
	if _, err := probe(context.Background(), exe, args, "1.3.2", 0); err == nil {
		t.Error("an exit status of 1 was accepted for a tool expected to exit 0")
	}
	line, err := probe(context.Background(), exe, args, "1.3.2", 1)
	if err != nil || !strings.Contains(line, "1.3.2") {
		t.Errorf("probe = %q, %v; want the version line", line, err)
	}
	if _, err := probe(context.Background(), exe, args, "1.3.2", 2); err == nil {
		t.Error("an exit status of 1 was accepted for a tool expected to exit 2")
	}
}

func TestFakeTool(t *testing.T) {
	if os.Getenv("OT_TEST_FAKE_TOOL") == "" {
		t.Skip("only run as a child of TestProbeAcceptsTheExitStatusAToolIsKnownFor")
	}
	fmt.Println("Fake tool version 1.3.2")
	os.Exit(1)
}

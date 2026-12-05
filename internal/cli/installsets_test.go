package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestInstallList(t *testing.T) {
	for _, c := range []struct {
		args []string
		want []wantedTool
		err  string
	}{
		{[]string{"sherlock", "maigret"}, []wantedTool{{"sherlock", ""}, {"maigret", ""}}, ""},
		{[]string{"Sherlock@0.16.0"}, []wantedTool{{"sherlock", "0.16.0"}}, ""},
		// What a list file may hold: a note after the name, spaces, a line
		// that is only a note.
		{[]string{"subfinder@2.14.0  # subdomains", " dnsx ", "# web"}, []wantedTool{{"subfinder", "2.14.0"}, {"dnsx", ""}}, ""},
		// A name given twice is one install, at the version either gives.
		{[]string{"dnsx", "httpx", "dnsx"}, []wantedTool{{"dnsx", ""}, {"httpx", ""}}, ""},
		{[]string{"dnsx", "dnsx@1.2.3"}, []wantedTool{{"dnsx", "1.2.3"}}, ""},
		{[]string{"dnsx@1.2.3", "dnsx"}, []wantedTool{{"dnsx", "1.2.3"}}, ""},
		{[]string{"dnsx@1.2.3", "dnsx@1.2.3"}, []wantedTool{{"dnsx", "1.2.3"}}, ""},
		{[]string{"dnsx@1.2.3", "dnsx@1.3.0"}, nil, "both 1.2.3 and 1.3.0"},
		{[]string{"dnsx@"}, nil, "not a tool or tool@version"},
		{[]string{"@1.2.3"}, nil, "not a tool or tool@version"},
	} {
		got, err := installList(c.args)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("installList(%q): err = %v; want one mentioning %q", c.args, err, c.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("installList(%q) = %v, %v; want %v", c.args, got, err, c.want)
		}
	}
}

func TestInCategory(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")

	got, err := a.inCategory(" Test ")
	if err != nil || !reflect.DeepEqual(got, []string{"acme"}) {
		t.Errorf("inCategory(test) = %v, %v; want acme alone", got, err)
	}

	// A misspelt category must not install nothing and call it done.
	_, err = a.inCategory("usernames")
	if err == nil || !strings.Contains(err.Error(), "username") || !strings.Contains(err.Error(), "test") {
		t.Errorf("err = %v; want it to list the categories there are", err)
	}

	// Every tool is in a category that can be asked for.
	for _, tool := range a.reg.All() {
		for _, c := range tool.Categories {
			if !hasFold(a.categories(), c) {
				t.Errorf("%s is in %q, which categories() does not list", tool.Name, c)
			}
		}
	}

	// A category whose tools have no build for this machine says so.
	a.env.OS, a.env.Arch = "plan9", "mips"
	if _, err := a.inCategory("test"); err == nil || !strings.Contains(err.Error(), "plan9/mips") {
		t.Errorf("err = %v; want it to say nothing in the category installs on plan9/mips", err)
	}
}

// runInstall runs `ot install` with these arguments.
func runInstall(t *testing.T, a *app, stdin string, args ...string) error {
	t.Helper()
	cmd := a.installCmd()
	cmd.SetArgs(args)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	return cmd.ExecuteContext(context.Background())
}

// runList runs `ot list` with these arguments and returns what it printed.
func runList(t *testing.T, a *app, args ...string) (string, error) {
	t.Helper()
	cmd := a.listCmd()
	var out bytes.Buffer
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

func TestInstallAtAVersionByCategoryAndFromAFile(t *testing.T) {
	u := newUpstream(t, "1.0.0", "1.1.0", "2.0.0")
	a := otWith(t, u, "1.0.0")

	// tool@version installs that version, not the pinned one.
	if err := runInstall(t, a, "", "acme@1.1.0"); err != nil {
		t.Fatal(err)
	}
	if got := a.st.Get("acme"); got == nil || got.Version != "1.1.0" {
		t.Fatalf("installed %+v; want acme 1.1.0", got)
	}

	// --lock writes what is installed, and nothing else.
	lock, err := runList(t, a, "--lock")
	if err != nil || lock != "acme@1.1.0\n" {
		t.Fatalf("list --lock printed %q, %v; want acme@1.1.0 alone", lock, err)
	}

	// A category installs the pinned version, as naming the tool would.
	if err := runInstall(t, a, "", "--category", "test"); err != nil {
		t.Fatal(err)
	}
	if got := a.st.Get("acme"); got.Version != "1.0.0" {
		t.Errorf("after --category the version is %s; want the pinned 1.0.0", got.Version)
	}

	// The list from the first machine brings the second to the same version,
	// from a file and from standard input.
	file := filepath.Join(t.TempDir(), "tools.txt")
	if err := os.WriteFile(file, []byte("# the tools this team uses\n\n"+lock), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runInstall(t, a, "", "--from", file); err != nil {
		t.Fatal(err)
	}
	if got := a.st.Get("acme"); got.Version != "1.1.0" {
		t.Errorf("after --from the version is %s; want 1.1.0", got.Version)
	}
	if err := runInstall(t, a, "acme@2.0.0  # newer\n", "--from", "-"); err != nil {
		t.Fatal(err)
	}
	if got := a.st.Get("acme"); got.Version != "2.0.0" {
		t.Errorf("after --from - the version is %s; want 2.0.0", got.Version)
	}
}

func TestInstallRefusesRequestsThatContradictThemselves(t *testing.T) {
	u := newUpstream(t, "1.0.0", "1.1.0")
	a := otWith(t, u, "1.0.0")
	empty := filepath.Join(t.TempDir(), "empty.txt")
	if err := os.WriteFile(empty, []byte("# nothing yet\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"acme@1.0.0", "acme@1.1.0"}, "both 1.0.0 and 1.1.0"},
		{[]string{"acme@1.0.0", "--version", "1.1.0"}, "names a version"},
		{[]string{"acme@1.0.0", "--latest"}, "names a version"},
		{[]string{"acme", "sherlock", "--version", "1.1.0"}, "tool@version"},
		{[]string{"--all", "--category", "test"}, "--all"},
		{[]string{"--category", "nothing-like-this"}, "no tool is in the category"},
		{[]string{"--from", empty}, "holds no tools"},
		{[]string{"--from", filepath.Join(t.TempDir(), "missing.txt")}, "missing.txt"},
	} {
		err := runInstall(t, a, "", c.args...)
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("ot install %s: err = %v; want one mentioning %q", strings.Join(c.args, " "), err, c.says)
		}
		if a.st.Get("acme") != nil {
			t.Fatalf("ot install %s installed acme all the same", strings.Join(c.args, " "))
		}
	}
}

func TestListNamesAndLock(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")

	// Nothing installed: a lock file with nothing in it, not an error.
	if out, err := runList(t, a, "--lock"); err != nil || out != "" {
		t.Errorf("list --lock with nothing installed printed %q, %v", out, err)
	}

	names, err := runList(t, a, "--names", "--category", "test")
	if err != nil || names != "acme\n" {
		t.Errorf("list --names -c test printed %q, %v; want acme alone", names, err)
	}
	all, err := runList(t, a, "--names")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(strings.Fields(all)), len(a.reg.All()); got != want {
		t.Errorf("list --names printed %d names; the registry holds %d", got, want)
	}
	// What --names prints is what install takes.
	wanted, err := installList(strings.Split(all, "\n"))
	if err != nil || len(wanted) != len(a.reg.All()) {
		t.Errorf("install read %d tools from list --names, %v", len(wanted), err)
	}

	for _, args := range [][]string{{"--names", "--lock"}, {"--json", "--names"}, {"--json", "--lock"}} {
		if _, err := runList(t, a, args...); err == nil {
			t.Errorf("list %s was accepted; they are three different outputs", strings.Join(args, " "))
		}
	}
}

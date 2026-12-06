package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestToolchain(t *testing.T) {
	for _, c := range []struct{ gomod, want string }{
		{"module x\n\ngo 1.27.4\n", "go1.27.4"},
		{"module x\r\n\r\ngo 1.27.4\r\n", "go1.27.4"},
		// A toolchain line says which release to build with.
		{"module x\n\ngo 1.27.0\n\ntoolchain go1.27.6\n", "go1.27.6"},
		// A language version is not one release.
		{"module x\n\ngo 1.27\n", ""},
		{"module x\n", ""},
	} {
		got, err := toolchain([]byte(c.gomod))
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("toolchain(%q) = %q, %v; want %q", c.gomod, got, err, c.want)
		}
	}

	// The repository's own go.mod must name one, or no release can be built.
	gomod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := toolchain(gomod); err != nil {
		t.Error(err)
	}
}

func TestBuildEnvTakesNothingFromTheMachine(t *testing.T) {
	base := []string{
		"PATH=/usr/bin", "HOME=/home/someone",
		"GOFLAGS=-tags=mine", "GOAMD64=v3", "goarm64=v9.0", "GOEXPERIMENT=boringcrypto",
		"CGO_ENABLED=1", "CGO_CFLAGS=-O3", "GOOS=plan9", "GOTOOLCHAIN=local", "GOWORK=/somewhere/go.work",
		"GOPROXY=https://from.the.environment",
	}
	settings := map[string]string{"GOPROXY": "https://proxy.example", "GOMODCACHE": "/cache/mod", "GOPRIVATE": ""}
	env := buildEnv(base, settings, "linux", "arm64", "go1.27.4")

	got := map[string]string{}
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		if _, twice := got[name]; twice {
			t.Errorf("%s is set twice", name)
		}
		got[name] = value
	}
	want := map[string]string{
		"PATH": "/usr/bin", "HOME": "/home/someone",
		"GOPROXY": "https://proxy.example", "GOMODCACHE": "/cache/mod",
		"GOENV": "off", "GOFLAGS": "-mod=readonly", "GOWORK": "off", "GOTOOLCHAIN": "go1.27.4",
		"GOOS": "linux", "GOARCH": "arm64", "CGO_ENABLED": "0", "GOAMD64": "v1", "GOARM64": "v8.0",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the build would run with\n%v\nwant\n%v", got, want)
	}
}

func TestBuildArgs(t *testing.T) {
	args := strings.Join(buildArgs("1.2.3", "1700000000", "pkg.serial", "out/ot"), " ")
	for _, want := range []string{"-trimpath", "-buildvcs=false", "-X main.version=1.2.3", "-X pkg.serial=1700000000", "-o out/ot ./cmd/ot"} {
		if !strings.Contains(args, want) {
			t.Errorf("go %s\nlacks %s", args, want)
		}
	}
}

// gitRepo makes a repository with one commit, set up as Git for Windows
// sets one up: files are checked out with CRLF line endings.
func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL="+filepath.Join(dir, "no-such-config"), "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
			"GIT_AUTHOR_DATE=2026-01-02T03:04:05Z", "GIT_COMMITTER_DATE=2026-01-02T03:04:05Z")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("config", "core.autocrlf", "true")
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	git("commit", "-q", "-m", "first")
	// Check the files out afresh, so the directory holds what a clone would.
	git("rm", "-q", "-r", "--cached", ".")
	git("reset", "-q", "--hard")
	return dir
}

func TestExportIsTheCommitNotTheDirectory(t *testing.T) {
	repo := gitRepo(t, map[string]string{
		"go.mod":                        "module x\n\ngo 1.27.4\n",
		"internal/manifests/tool.yaml":  "name: tool\nversion: \"1.0.0\"\n",
		"internal/manifests/other.yaml": "name: other\n",
	})
	manifest := filepath.Join(repo, "internal", "manifests", "tool.yaml")
	checkedOut, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(checkedOut, []byte("\r\n")) {
		t.Skip("this git did not check the file out with CRLF line endings, so there is nothing to tell apart")
	}

	// What a directory gathers between a commit and a release.
	if err := os.WriteFile(manifest, []byte("name: tool\r\nversion: \"9.9.9\"\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "internal", "manifests", "mine.yaml"), []byte("name: mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	c, err := exportCommit(repo, dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "internal", "manifests", "tool.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "name: tool\nversion: \"1.0.0\"\n" {
		t.Errorf("the export holds %q; want the committed file, with the line endings it was committed with", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "internal", "manifests", "mine.yaml")); err == nil {
		t.Error("a file that was never committed was exported")
	}
	if _, err := os.Stat(filepath.Join(dir, "internal", "manifests", "other.yaml")); err != nil {
		t.Errorf("a committed file is missing: %v", err)
	}
	if len(c.hash) != 40 || c.time != "1767323045" {
		t.Errorf("commit = %+v; want a full hash and the commit's time, 1767323045", c)
	}
	changed := strings.Join(c.changed, " ")
	if len(c.changed) != 2 || !strings.Contains(changed, "tool.yaml") || !strings.Contains(changed, "mine.yaml") {
		t.Errorf("changed = %q; want the edited file and the new one", c.changed)
	}

	// The same commit exports to the same files from a clean directory.
	clean := gitRepo(t, map[string]string{"go.mod": "module x\n\ngo 1.27.4\n"})
	c2, err := exportCommit(clean, t.TempDir())
	if err != nil || len(c2.changed) != 0 {
		t.Errorf("a clean directory reported changes: %q, %v", c2.changed, err)
	}
}

func TestExportOutsideARepositoryFails(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	// Keep git from finding a repository above the temporary directory.
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	if _, err := exportCommit(dir, t.TempDir()); err == nil {
		t.Error("a directory that is not a repository was exported")
	}
}

func TestArchivesAreTheSameBytesEachTime(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{}
	for name, content := range map[string]string{"ot": "a program", "README.md": "# ot\n", "LICENSE": "Apache\n"} {
		path := filepath.Join(dir, name+".src")
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		files[name] = path
	}
	for _, pack := range []struct {
		name string
		do   func(string, map[string]string) error
	}{{"a.zip", packZip}, {"a.tar.gz", packTarGz}} {
		var sums []string
		for _, sub := range []string{"one", "two"} {
			out := filepath.Join(dir, sub)
			if err := os.MkdirAll(out, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := pack.do(filepath.Join(out, pack.name), files); err != nil {
				t.Fatal(err)
			}
			sum, err := sha256File(filepath.Join(out, pack.name))
			if err != nil {
				t.Fatal(err)
			}
			sums = append(sums, sum)
		}
		if sums[0] != sums[1] {
			t.Errorf("%s packed to different bytes the second time", pack.name)
		}
	}
}

func TestCompare(t *testing.T) {
	a, b, c := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	built := checksumList([]byte(a + "  ot_1_linux_amd64.tar.gz\n" + b + "  ot_1_windows_amd64.zip\n" + c + "  ot_1_darwin_arm64.tar.gz\n"))
	if len(built) != 3 {
		t.Fatalf("read %d entries; want 3", len(built))
	}

	// The same list, as a server on Windows might hand it out.
	same := checksumList([]byte(strings.ToUpper(a) + "  ot_1_linux_amd64.tar.gz\r\n" + b + " *ot_1_windows_amd64.zip\r\n" + c + "  ot_1_darwin_arm64.tar.gz\r\n"))
	if lines, differ := compare(built, same); differ != 0 || len(lines) != 3 {
		t.Errorf("the same list differs in %d: %q", differ, lines)
	}

	other := checksumList([]byte(a + "  ot_1_linux_amd64.tar.gz\n" + c + "  ot_1_windows_amd64.zip\n" + c + "  ot_1_freebsd_amd64.tar.gz\n"))
	lines, differ := compare(built, other)
	if differ != 3 {
		t.Errorf("differ = %d; want 3: one changed, one not published, one published and not built", differ)
	}
	got := strings.Join(lines, "\n")
	for _, want := range []string{
		"same     ot_1_linux_amd64.tar.gz",
		"differs  ot_1_windows_amd64.zip: built " + b + ", published " + c,
		"missing  ot_1_darwin_arm64.tar.gz",
		"extra    ot_1_freebsd_amd64.tar.gz",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the comparison lacks %q:\n%s", want, got)
		}
	}

	// An empty or unrelated file is not a match.
	if _, differ := compare(built, checksumList([]byte("<html>not found</html>"))); differ != 3 {
		t.Errorf("a page that is not a list matched: differ = %d", differ)
	}
}

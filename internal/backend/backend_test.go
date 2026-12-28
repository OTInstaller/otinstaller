package backend

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/state"
)

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// release serves a fake GitHub release and returns an Env pointed at it.
func release(t *testing.T, archive []byte, checksums string) *Env {
	t.Helper()
	t.Setenv("OT_HOME", t.TempDir())
	mux := http.NewServeMux()
	mux.HandleFunc("/acme/tool/releases/download/v1.2.3/tool_1.2.3_linux_amd64.zip", func(w http.ResponseWriter, _ *http.Request) {
		w.Write(archive)
	})
	mux.HandleFunc("/acme/tool/releases/download/v1.2.3/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(checksums))
	})
	mux.HandleFunc("/repos/acme/tool/releases/latest", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"tag_name":"v1.3.0"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	env := NewEnv()
	env.OS, env.Arch = "linux", "amd64"
	env.GitHubURL, env.GitHubAPI = srv.URL, srv.URL
	env.Stderr = &bytes.Buffer{}
	return env
}

var (
	tool   = &registry.Tool{Name: "tool"}
	method = &registry.Method{
		Method: registry.GitHub, Repo: "acme/tool", Version: "1.2.3", TagPrefix: "v", Bin: "tool",
		Checksums: "checksums.txt",
		Assets:    map[string]string{"linux/amd64": "tool_{version}_linux_amd64.zip"},
	}
)

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestGitHubInstallVerifiesAndUnpacks(t *testing.T) {
	archive := zipOf(t, map[string]string{"tool-1.2.3/tool": "#!/bin/sh\n", "tool-1.2.3/README": "hi"})
	env := release(t, archive, "deadbeef  other.zip\n"+sum(archive)+"  tool_1.2.3_linux_amd64.zip\n")
	g := &github{env}

	inst, err := g.Install(context.Background(), tool, method, "1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(paths.ToolDir("tool", "1.2.3"), "tool-1.2.3", "tool")
	if inst.Bin != want {
		t.Errorf("Bin = %s; want %s", inst.Bin, want)
	}
	if _, err := os.Stat(inst.Bin); err != nil {
		t.Errorf("binary was not unpacked: %v", err)
	}

	if v, err := g.Latest(context.Background(), method); err != nil || v != "1.3.0" {
		t.Errorf("Latest = %q, %v; want 1.3.0", v, err)
	}

	if err := g.Remove(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(inst.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("install directory survived Remove")
	}
}

func TestGitHubInstallRejectsChecksumMismatch(t *testing.T) {
	archive := zipOf(t, map[string]string{"tool": "x"})
	env := release(t, archive, strings.Repeat("0", 64)+"  tool_1.2.3_linux_amd64.zip\n")

	_, err := (&github{env}).Install(context.Background(), tool, method, "1.2.3")
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v; want checksum mismatch", err)
	}
	if _, err := os.Stat(paths.ToolDir("tool", "1.2.3")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a download that failed verification was installed")
	}
}

func TestGitHubInstallNeedsChecksumEntry(t *testing.T) {
	archive := zipOf(t, map[string]string{"tool": "x"})
	env := release(t, archive, sum(archive)+"  some_other_file.zip\n")
	if _, err := (&github{env}).Install(context.Background(), tool, method, "1.2.3"); err == nil {
		t.Fatal("install succeeded without a checksum for the asset")
	}
}

func TestGitHubRemoveStaysInsideToolsDir(t *testing.T) {
	env := release(t, nil, "")
	outside := t.TempDir()
	inst := &state.Installed{Name: "tool", Dir: outside}
	if err := (&github{env}).Remove(context.Background(), inst); err == nil {
		t.Fatal("Remove deleted a directory outside ot's tools directory")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("directory outside ot home was removed")
	}
}

func TestExtractRejectsPathTraversal(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "evil.zip")
	if err := os.WriteFile(archive, zipOf(t, map[string]string{"../../escaped": "x"}), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "out", "inner")
	if err := extract(archive, dest, "tool"); err == nil {
		t.Fatal("extract accepted an entry outside the destination")
	}
	if _, err := os.Stat(filepath.Join(dir, "escaped")); err == nil {
		t.Fatal("a file was written outside the destination")
	}
}

// fakeEnv has no network and a scripted PATH.
func fakeEnv(t *testing.T, goos string, onPath ...string) (*Env, *[][]string) {
	t.Helper()
	t.Setenv("OT_HOME", t.TempDir())
	var ran [][]string
	env := &Env{OS: goos, Arch: "amd64", Stderr: &bytes.Buffer{}}
	env.LookPath = func(name string) (string, error) {
		for _, p := range onPath {
			if p == name {
				return "/usr/bin/" + name, nil
			}
		}
		return "", exec.ErrNotFound
	}
	env.Run = func(_ context.Context, _ []string, name string, args ...string) error {
		ran = append(ran, append([]string{name}, args...))
		return nil
	}
	return env, &ran
}

var nmap = &registry.Method{
	Method: registry.System, Bin: "nmap",
	Packages: map[string]string{"winget": "Insecure.Nmap", "apt": "nmap", "dnf": "nmap"},
}

func TestSystemAdoptsExistingBinary(t *testing.T) {
	env, ran := fakeEnv(t, "linux", "nmap", "apt-get")
	inst, err := (&system{env}).Install(context.Background(), &registry.Tool{Name: "nmap"}, nmap, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(*ran) != 0 {
		t.Errorf("ran %v although nmap was already installed", *ran)
	}
	if inst.Version != SystemVersion || inst.Bin != "nmap" {
		t.Errorf("unexpected install record: %+v", inst)
	}
}

func TestSystemAsksBeforeInstalling(t *testing.T) {
	env, ran := fakeEnv(t, "linux", "dnf") // no apt-get: falls to dnf
	s := &system{env}
	nmapTool := &registry.Tool{Name: "nmap"}

	// Not interactive and no --yes: nothing runs, and the command is shown.
	_, err := s.Install(context.Background(), nmapTool, nmap, "")
	if err == nil || !strings.Contains(err.Error(), "sudo dnf install -y nmap") || len(*ran) != 0 {
		t.Fatalf("err = %v, ran = %v; want the dnf command printed and not run", err, *ran)
	}

	env.Interactive = true
	env.Confirm = func(string) (bool, error) { return false, nil }
	if _, err := s.Install(context.Background(), nmapTool, nmap, ""); err == nil || len(*ran) != 0 {
		t.Fatalf("declined prompt still ran %v", *ran)
	}

	env.Yes = true
	if _, err := s.Install(context.Background(), nmapTool, nmap, ""); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join((*ran)[0], " "); got != "sudo dnf install -y nmap" {
		t.Errorf("ran %q", got)
	}
}

func TestSystemNeedsAPackageManager(t *testing.T) {
	env, _ := fakeEnv(t, "linux")
	_, err := (&system{env}).Install(context.Background(), &registry.Tool{Name: "nmap", Homepage: "https://nmap.org"}, nmap, "")
	if err == nil {
		t.Fatal("install succeeded with no package manager")
	}
	if !strings.Contains(err.Error(), "https://nmap.org") {
		t.Errorf("the message does not say where to get the tool: %v", err)
	}
}

func TestAFailedPackageManagerIsNamed(t *testing.T) {
	env, _ := fakeEnv(t, "windows", "choco")
	env.Yes = true
	env.Run = func(context.Context, []string, string, ...string) error { return failedRun(t) }
	m := &registry.Method{Method: registry.System, Bin: "httrack", Packages: map[string]string{"choco": "httrack"}}
	_, err := (&system{env}).Install(context.Background(), &registry.Tool{Name: "httrack"}, m, "")
	var ce *CommandError
	if !errors.As(err, &ce) || ce.Reason != ReasonPackageManager || ce.ChainDetail() != "choco" {
		t.Fatalf("err = %#v; want the package manager that failed", err)
	}
	if !strings.Contains(err.Error(), "Run as administrator") {
		t.Errorf("the message does not say what Chocolatey needs: %v", err)
	}
}

func TestWingetAsksOnlyItsOwnSource(t *testing.T) {
	env, ran := fakeEnv(t, "windows", "winget")
	env.Yes = true
	if _, err := (&system{env}).Install(context.Background(), &registry.Tool{Name: "nmap"}, nmap, ""); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join((*ran)[0], " "); !strings.Contains(got, "--id Insecure.Nmap -e --source winget ") {
		t.Errorf("ran %q; want the winget source named", got)
	}
}

func TestUVInstallCommand(t *testing.T) {
	env, _ := fakeEnv(t, "linux")
	var got []string
	env.EnsureUV = func(context.Context) (string, error) { return "/opt/uv", nil }
	env.RunQuiet = func(_ context.Context, extra []string, name string, args ...string) (string, error) {
		got = append([]string{name}, args...)
		if !strings.Contains(strings.Join(extra, " "), "UV_TOOL_DIR="+paths.UVTools()) {
			t.Errorf("uv was not pointed at ot's tool directory: %v", extra)
		}
		// Stand in for uv creating the executable.
		os.MkdirAll(paths.UVBin(), 0o755)
		return "", os.WriteFile(filepath.Join(paths.UVBin(), "dnstwist"), nil, 0o755)
	}
	m := &registry.Method{Method: registry.UV, Package: "dnstwist", Bin: "dnstwist", With: []string{"dnspython"}}
	inst, err := (&uv{env}).Install(context.Background(), &registry.Tool{Name: "dnstwist"}, m, "2025")
	if err != nil {
		t.Fatal(err)
	}
	if want := "/opt/uv tool install --force dnstwist==2025 --with dnspython"; strings.Join(got, " ") != want {
		t.Errorf("ran %q; want %q", strings.Join(got, " "), want)
	}
	if inst.Bin != filepath.Join(paths.UVBin(), "dnstwist") {
		t.Errorf("Bin = %s", inst.Bin)
	}

	// A git spec replaces package==version.
	m = &registry.Method{Method: registry.UV, Package: "dnstwist", Bin: "dnstwist", Spec: "git+https://example.com/x@{version}"}
	if _, err := (&uv{env}).Install(context.Background(), &registry.Tool{Name: "dnstwist"}, m, "4.1"); err != nil {
		t.Fatal(err)
	}
	if got[4] != "git+https://example.com/x@4.1" {
		t.Errorf("spec = %q", got[4])
	}
}

func TestUVInstallReportsUVOutputOnFailure(t *testing.T) {
	env, _ := fakeEnv(t, "linux")
	env.EnsureUV = func(context.Context) (string, error) { return "/opt/uv", nil }
	env.RunQuiet = func(context.Context, []string, string, ...string) (string, error) {
		return "error: No solution found", errors.New("exit status 1")
	}
	m := &registry.Method{Method: registry.UV, Package: "x", Bin: "x"}
	_, err := (&uv{env}).Install(context.Background(), &registry.Tool{Name: "x"}, m, "1")
	if err == nil || !strings.Contains(err.Error(), "No solution found") {
		t.Fatalf("err = %v; want uv's own output included", err)
	}
}

func TestDockerInstallAndRunArgs(t *testing.T) {
	env, ran := fakeEnv(t, "linux", "docker")
	d := &docker{env}
	m := &registry.Method{Method: registry.Docker, Image: "acme/tool", Tag: "v{version}", RunArgs: []string{"-v", "{cwd}:/work"}}
	inst, err := d.Install(context.Background(), &registry.Tool{Name: "tool"}, m, "1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join((*ran)[0], " "); got != "/usr/bin/docker pull acme/tool:v1.2.3" {
		t.Errorf("ran %q", got)
	}
	cwd, _ := os.Getwd()
	got := strings.Join(d.runArgs(inst, []string{"-d", "example.com"}), " ")
	if want := "run --rm -i -v " + cwd + ":/work acme/tool:v1.2.3 -d example.com"; got != want {
		t.Errorf("docker args = %q; want %q", got, want)
	}

	env2, _ := fakeEnv(t, "linux")
	if _, err := (&docker{env2}).Install(context.Background(), &registry.Tool{Name: "tool"}, m, "1.2.3"); err == nil {
		t.Fatal("install succeeded without docker on PATH")
	}
}

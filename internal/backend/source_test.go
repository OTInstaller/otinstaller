package backend

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
)

func tarGzOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// sourceEnv serves a tag's source archive like GitHub, and stands in for
// uv: creating a virtual environment writes its python, and each call is
// recorded.
func sourceEnv(t *testing.T, archive []byte) (*Env, *[][]string) {
	t.Helper()
	t.Setenv("OT_HOME", t.TempDir())
	mux := http.NewServeMux()
	mux.HandleFunc("/acme/proj/archive/refs/tags/v1.0.tar.gz", func(w http.ResponseWriter, _ *http.Request) { w.Write(archive) })
	mux.HandleFunc("/repos/acme/proj/releases/latest", func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) })
	mux.HandleFunc("/repos/acme/proj/tags", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`[{"name":"v1.1"},{"name":"v1.0"}]`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	env := NewEnv()
	env.OS, env.Arch = "linux", "amd64"
	env.GitHubURL, env.GitHubAPI = srv.URL, srv.URL
	env.Stderr = &bytes.Buffer{}
	env.EnsureUV = func(context.Context) (string, error) { return "/opt/uv", nil }
	var calls [][]string
	env.RunQuiet = func(_ context.Context, _ []string, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		if args[0] == "venv" {
			python := filepath.Join(args[2], "bin", "python")
			os.MkdirAll(filepath.Dir(python), 0o755)
			return "", os.WriteFile(python, nil, 0o755)
		}
		return "", nil
	}
	return env, &calls
}

func projMethod(hash string) *registry.Method {
	return &registry.Method{
		Method: registry.Source, Repo: "acme/proj", Version: "1.0", TagPrefix: "v", Bin: "proj",
		Entry: "proj.py", Python: "3.11", With: []string{"extra"}, SourceSHA256: hash,
	}
}

var projTool = &registry.Tool{Name: "proj"}

func TestSourceInstallVerifiesUnpacksAndBuildsEnvironment(t *testing.T) {
	archive := tarGzOf(t, map[string]string{"proj-1.0/proj.py": "print(1)", "proj-1.0/requirements.txt": "requests\n"})
	env, calls := sourceEnv(t, archive)
	s := &source{env}

	inst, err := s.Install(context.Background(), projTool, projMethod(sum(archive)), "1.0")
	if err != nil {
		t.Fatal(err)
	}
	dest := paths.ToolDir("proj", "1.0")
	if inst.Entry != filepath.Join(dest, "proj.py") || inst.Bin != filepath.Join(dest, ".venv", "bin", "python") {
		t.Errorf("install record = %+v", inst)
	}
	// The environment is created where it stays, after the move.
	want := []string{
		"/opt/uv venv --quiet " + filepath.Join(dest, ".venv") + " --python 3.11",
		"/opt/uv pip install --quiet --compile-bytecode --python " + inst.Bin + " -r " + filepath.Join(dest, "requirements.txt") + " extra",
	}
	for i, w := range want {
		if got := strings.Join((*calls)[i], " "); got != w {
			t.Errorf("uv call %d = %q; want %q", i, got, w)
		}
	}

	// Build constraints go to uv as a file, written before it runs.
	m := projMethod(sum(archive))
	m.BuildConstraints = []string{"cython<3"}
	*calls = nil
	var constraints string
	env.RunQuiet = func(_ context.Context, _ []string, _ string, args ...string) (string, error) {
		*calls = append(*calls, args)
		if args[0] == "venv" {
			python := filepath.Join(args[2], "bin", "python")
			os.MkdirAll(filepath.Dir(python), 0o755)
			return "", os.WriteFile(python, nil, 0o755)
		}
		for i, a := range args {
			if a == "--build-constraint" {
				data, _ := os.ReadFile(args[i+1])
				constraints = string(data)
			}
		}
		return "", nil
	}
	if _, err := s.Install(context.Background(), projTool, m, "1.0"); err != nil {
		t.Fatal(err)
	}
	if constraints != "cython<3\n" {
		t.Errorf("build constraints given to uv = %q; want %q", constraints, "cython<3\n")
	}
	cmd, err := s.Command(inst, []string{"-x"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cmd.Args[1:], " "); got != inst.Entry+" -x" {
		t.Errorf("command args = %q; want the script, then the user's arguments", got)
	}

	if v, err := s.Latest(context.Background(), projMethod("")); err != nil || v != "1.1" {
		t.Errorf("Latest = %q, %v; want the newest tag when there are no releases", v, err)
	}

	if err := s.Remove(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Error("the install directory survived Remove")
	}
}

func TestSourceInstallRefusesWhatItCannotVerify(t *testing.T) {
	archive := tarGzOf(t, map[string]string{"proj-1.0/proj.py": "", "proj-1.0/requirements.txt": ""})
	env, calls := sourceEnv(t, archive)
	s := &source{env}

	_, err := s.Install(context.Background(), projTool, projMethod(strings.Repeat("0", 64)), "1.0")
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v; want a checksum mismatch", err)
	}
	if _, err := s.Install(context.Background(), projTool, projMethod(sum(archive)), "1.1"); err == nil {
		t.Error("a version other than the pinned one was installed without a hash to check it")
	}
	if len(*calls) != 0 {
		t.Errorf("uv ran %v for an install that should have stopped first", *calls)
	}
	if _, err := os.Stat(paths.ToolDir("proj", "1.0")); !errors.Is(err, os.ErrNotExist) {
		t.Error("something was installed")
	}
}

func TestSourceInstallCleansUpWhenDependenciesFail(t *testing.T) {
	archive := tarGzOf(t, map[string]string{"proj-1.0/proj.py": "", "proj-1.0/requirements.txt": "nope\n"})
	env, _ := sourceEnv(t, archive)
	env.RunQuiet = func(_ context.Context, _ []string, _ string, args ...string) (string, error) {
		if args[0] == "pip" {
			return "No solution found", errors.New("exit status 1")
		}
		return "", nil
	}
	_, err := (&source{env}).Install(context.Background(), projTool, projMethod(sum(archive)), "1.0")
	if err == nil || !strings.Contains(err.Error(), "No solution found") {
		t.Fatalf("err = %v; want uv's own message", err)
	}
	if _, err := os.Stat(paths.ToolDir("proj", "1.0")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a half-installed tool was left behind")
	}
}

func TestSourceManifestValidation(t *testing.T) {
	good := "name: x\ndescription: d\ninstall:\n  - method: source\n    repo: a/b\n    version: '1'\n    bin: x\n    entry: x.py\n    source_sha256: " + strings.Repeat("a", 64) + "\n"
	if _, err := registry.Parse([]byte(good)); err != nil {
		t.Fatalf("a valid source manifest was refused: %v", err)
	}
	for name, bad := range map[string]string{
		"no hash":         strings.Replace(good, strings.Repeat("a", 64), "abc", 1),
		"no entry":        strings.Replace(good, "    entry: x.py\n", "", 1),
		"entry escapes":   strings.Replace(good, "entry: x.py", "entry: ../x.py", 1),
		"absolute":        strings.Replace(good, "entry: x.py", "entry: /x.py", 1),
		"requirements up": strings.Replace(good, "entry: x.py", "entry: x.py\n    requirements: ../r.txt", 1),
	} {
		if _, err := registry.Parse([]byte(bad)); err == nil {
			t.Errorf("%s: an invalid source manifest was accepted", name)
		}
	}
}

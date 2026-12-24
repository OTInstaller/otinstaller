package backend

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
)

const noWheel = "  x Failed to build `ujson==5.12.1`\n  The build backend returned an error"

// Each Python uv was asked to install on, and the error the install ended with.
func pythonsTried(t *testing.T, goos, arch string, m *registry.Method, worksOn string) ([]string, error) {
	t.Helper()
	env, _ := fakeEnv(t, goos)
	env.Arch = arch
	env.EnsureUV = func(context.Context) (string, error) { return "/opt/uv", nil }
	var tried []string
	env.RunQuiet = func(_ context.Context, _ []string, _ string, args ...string) (string, error) {
		python := ""
		for i, a := range args {
			if a == "--python" {
				python = args[i+1]
			}
		}
		tried = append(tried, python)
		if python != worksOn {
			return noWheel, failedRun(t)
		}
		os.MkdirAll(paths.UVBin(), 0o755)
		return "", os.WriteFile(filepath.Join(paths.UVBin(), env.exe("x")), nil, 0o755)
	}
	_, err := (&uv{env}).Install(context.Background(), &registry.Tool{Name: "x"}, m, "1")
	return tried, err
}

func TestAPackageWithNoBuildForThisPythonIsTriedOnAnother(t *testing.T) {
	t.Setenv("UV_PYTHON", "")
	free := &registry.Method{Method: registry.UV, Package: "x", Bin: "x"}
	pinned := &registry.Method{Method: registry.UV, Package: "x", Bin: "x", Python: "3.12"}
	emulated := "cpython-3.13-windows-x86_64-none"
	for _, c := range []struct {
		name, os, arch string
		m              *registry.Method
		worksOn, want  string
		ok             bool
	}{
		{"uv's choice works", "linux", "amd64", free, "", "", true},
		{"an older Python works", "linux", "amd64", free, "3.13", ",3.13", true},
		{"none works", "linux", "amd64", free, "none", ",3.13", false},
		{"the manifest names the Python", "linux", "amd64", pinned, "none", "3.12", false},
		{"Windows on ARM runs x86-64 too", "windows", "arm64", free, emulated, ",3.13," + emulated, true},
		{"with the Python the manifest names", "windows", "arm64", pinned, "cpython-3.12-windows-x86_64-none", "3.12,cpython-3.12-windows-x86_64-none", true},
	} {
		tried, err := pythonsTried(t, c.os, c.arch, c.m, c.worksOn)
		if got := strings.Join(tried, ","); got != c.want || (err == nil) != c.ok {
			t.Errorf("%s: tried %q, err %v; want %q", c.name, got, err, c.want)
		}
	}

	t.Setenv("UV_PYTHON", "3.15")
	if tried, _ := pythonsTried(t, "linux", "amd64", free, "3.13"); len(tried) != 1 {
		t.Errorf("tried %q although UV_PYTHON names the Python to use", tried)
	}
}

func TestOnlyAFailedBuildIsTriedOnAnotherPython(t *testing.T) {
	t.Setenv("UV_PYTHON", "")
	env, _ := fakeEnv(t, "linux")
	env.EnsureUV = func(context.Context) (string, error) { return "/opt/uv", nil }
	runs := 0
	env.RunQuiet = func(context.Context, []string, string, ...string) (string, error) {
		runs++
		return "error: No solution found when resolving dependencies", failedRun(t)
	}
	m := &registry.Method{Method: registry.UV, Package: "x", Bin: "x"}
	if _, err := (&uv{env}).Install(context.Background(), &registry.Tool{Name: "x"}, m, "1"); err == nil || runs != 1 {
		t.Errorf("err = %v after %d runs of uv; want one run", err, runs)
	}
}

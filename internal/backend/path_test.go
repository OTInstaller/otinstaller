package backend

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// A package manager on Windows adds its directory to the PATH new
// terminals get, not to the PATH of the terminal that ran it.
func TestLookPathFindsWhatWasJustInstalledOnWindows(t *testing.T) {
	onPath, justInstalled, shims := t.TempDir(), t.TempDir(), t.TempDir()
	touch(t, filepath.Join(justInstalled, "nmap.exe"))
	touch(t, filepath.Join(shims, "nmap.exe"))
	t.Setenv("PATH", onPath+string(os.PathListSeparator)+shims)
	t.Setenv("PATHEXT", ".COM;.EXE;.BAT;.CMD")

	env := &Env{OS: "windows", ShimDir: shims}
	env.SavedPath = func() []string { return []string{onPath, shims, justInstalled} }
	got, err := env.lookPath("nmap")
	if err != nil || filepath.Dir(got) != justInstalled {
		t.Errorf("lookPath = %q, %v; want the copy in %s", got, err, justInstalled)
	}

	// What is on this terminal's PATH still wins.
	touch(t, filepath.Join(onPath, "nmap.exe"))
	if got, _ := env.lookPath("nmap"); filepath.Dir(got) != onPath {
		t.Errorf("lookPath = %q; want the copy on PATH", got)
	}

	// The shim directory is skipped in the saved PATH too.
	env.SavedPath = func() []string { return []string{shims} }
	if got, err := env.lookPath("whois"); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("lookPath(whois) = %q, %v; want not found", got, err)
	}
	os.Remove(filepath.Join(onPath, "nmap.exe"))
	if got, err := env.lookPath("nmap"); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("lookPath resolved to ot's own launcher: %q, %v", got, err)
	}
}

func TestLookPathElsewhereReadsOnlyPath(t *testing.T) {
	onPath, other := t.TempDir(), t.TempDir()
	touch(t, filepath.Join(other, "nmap"))
	t.Setenv("PATH", onPath)
	env := &Env{OS: "linux", SavedPath: func() []string { return []string{other} }}
	if got, err := env.lookPath("nmap"); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("lookPath = %q, %v; want not found", got, err)
	}
	touch(t, filepath.Join(onPath, "nmap"))
	if got, err := env.lookPath("nmap"); err != nil || filepath.Dir(got) != onPath {
		t.Errorf("lookPath = %q, %v", got, err)
	}
}

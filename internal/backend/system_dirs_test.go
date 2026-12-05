package backend

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/otinstaller/otinstaller/internal/registry"
)

// httrack's Windows installer puts httrack.exe in Program Files and never
// on PATH, so the manifest names the directory.
func TestSystemFindsAProgramInItsInstallDirectory(t *testing.T) {
	installDir := filepath.Join(t.TempDir(), "WinHTTrack")
	t.Setenv("OT_TEST_PROGRAMS", filepath.Dir(installDir))
	httrack := &registry.Method{
		Method: registry.System, Bin: "httrack",
		Packages: map[string]string{"choco": "httrack"},
		Dirs:     []string{"${OT_TEST_PROGRAMS}/WinHTTrack"},
	}
	tool := &registry.Tool{Name: "httrack"}
	exe := filepath.Join(installDir, "httrack.exe")

	// Installed by the package manager: the full path is recorded.
	env, ran := fakeEnv(t, "windows", "choco")
	env.Yes = true
	env.Run = func(_ context.Context, _ []string, name string, args ...string) error {
		*ran = append(*ran, append([]string{name}, args...))
		touch(t, exe)
		return nil
	}
	s := &system{env}
	inst, err := s.Install(context.Background(), tool, httrack, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(*ran) != 1 || inst.Bin != exe {
		t.Fatalf("ran %v, Bin = %q; want one install and Bin %q", *ran, inst.Bin, exe)
	}
	cmd, err := s.Command(inst, []string{"--version"})
	if err != nil || cmd.Path != exe {
		t.Errorf("Command = %v, %v; want %s", cmd, err, exe)
	}

	// Already there: adopted without running anything.
	env2, ran2 := fakeEnv(t, "windows", "choco")
	inst2, err := (&system{env2}).Install(context.Background(), tool, httrack, "")
	if err != nil || len(*ran2) != 0 || inst2.Bin != exe {
		t.Errorf("err = %v, ran = %v, Bin = %q; want %s adopted as it is", err, *ran2, inst2.Bin, exe)
	}

	// Deleted later: a clear error, not a confusing start failure.
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Command(inst, nil); err == nil {
		t.Error("Command succeeded for a program that is gone")
	}
}

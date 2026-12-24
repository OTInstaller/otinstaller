//go:build !windows

package backend

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
)

// killedBy is the error of a real program that a signal ended.
func killedBy(signal string) error {
	return exec.Command("sh", "-c", "kill -"+signal+" $$").Run()
}

func TestAUVTheSystemKillsIsTriedOnceMoreWithLess(t *testing.T) {
	env, _ := fakeEnv(t, "linux")
	env.EnsureUV = func(context.Context) (string, error) { return "/opt/uv", nil }
	m := &registry.Method{Method: registry.UV, Package: "x", Bin: "x"}
	runs, gentle := 0, false
	env.RunQuiet = func(_ context.Context, extra []string, _ string, _ ...string) (string, error) {
		runs++
		gentle = strings.Contains(strings.Join(extra, " "), "UV_CONCURRENT_BUILDS=1")
		return "", killedBy("KILL")
	}
	_, err := (&uv{env}).Install(context.Background(), &registry.Tool{Name: "x"}, m, "1")
	var ce *CommandError
	if !errors.As(err, &ce) || ce.Reason != ReasonKilled || runs != 2 || !gentle {
		t.Fatalf("err = %v after %d runs, gentle %v; want \"killed\" after a second, gentler run", err, runs, gentle)
	}
	if !strings.Contains(err.Error(), "memory") {
		t.Errorf("the message does not say what can be wrong: %v", err)
	}

	// The second run is enough when memory was the trouble.
	runs = 0
	env.RunQuiet = func(context.Context, []string, string, ...string) (string, error) {
		if runs++; runs == 1 {
			return "", killedBy("KILL")
		}
		os.MkdirAll(paths.UVBin(), 0o755)
		return "", os.WriteFile(filepath.Join(paths.UVBin(), "x"), []byte("x"), 0o755)
	}
	if _, err := (&uv{env}).Install(context.Background(), &registry.Tool{Name: "x"}, m, "1"); err != nil {
		t.Error(err)
	}

	// Someone who stops uv does not want it started again.
	runs = 0
	env.RunQuiet = func(context.Context, []string, string, ...string) (string, error) {
		runs++
		return "", killedBy("TERM")
	}
	_, err = (&uv{env}).Install(context.Background(), &registry.Tool{Name: "x"}, m, "1")
	if !errors.As(err, &ce) || ce.Reason != ReasonCancelled || runs != 1 {
		t.Errorf("err = %v after %d runs; want cancelled after one", err, runs)
	}
}

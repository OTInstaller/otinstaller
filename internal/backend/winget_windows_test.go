package backend

import (
	"context"
	"errors"
	"os/exec"
	"testing"

	"github.com/otinstaller/otinstaller/internal/registry"
)

// Only Windows keeps all 32 bits of an exit code, which winget uses.
func TestADeclinedWingetPromptIsCancelled(t *testing.T) {
	for code, want := range map[string]string{
		"-2147023673": ReasonCancelled,      // 0x800704C7
		"-1978335138": ReasonPackageManager, // 0x8A15005E
	} {
		env, _ := fakeEnv(t, "windows", "winget")
		env.Yes = true
		env.Run = func(context.Context, []string, string, ...string) error {
			return exec.Command("cmd", "/c", "exit "+code).Run()
		}
		_, err := (&system{env}).Install(context.Background(), &registry.Tool{Name: "nmap"}, nmap, "")
		var ce *CommandError
		if !errors.As(err, &ce) || ce.Reason != want {
			t.Errorf("exit %s: err = %#v; want reason %s", code, err, want)
		}
	}
}

package backend

import (
	"os/exec"
	"runtime"
	"testing"
)

// failedRun is the error of a real program that ended with status 1.
func failedRun(t *testing.T) error {
	t.Helper()
	cmd := exec.Command("sh", "-c", "exit 1")
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/c", "exit 1")
	}
	err := cmd.Run()
	if err == nil {
		t.Fatal("the program did not fail")
	}
	return err
}

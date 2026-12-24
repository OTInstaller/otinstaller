//go:build !windows

package oserr

import (
	"fmt"
	"io/fs"
	"os/exec"
	"syscall"
	"testing"
)

func TestReason(t *testing.T) {
	for n, want := range map[syscall.Errno]string{syscall.EACCES: Permission, syscall.ENOSPC: DiskFull, syscall.ENOEXEC: BadProgram, syscall.ENOENT: ""} {
		err := fmt.Errorf("starting: %w", &fs.PathError{Op: "fork/exec", Path: "/x", Err: n})
		if got := Reason(err); got != want {
			t.Errorf("Reason(errno %d) = %q; want %q", n, got, want)
		}
	}
}

func TestSignal(t *testing.T) {
	if got := Signal(exec.Command("sh", "-c", "kill -9 $$").Run()); got != 9 {
		t.Errorf("a program ended by SIGKILL: Signal = %d; want 9", got)
	}
	if got := Signal(exec.Command("sh", "-c", "exit 3").Run()); got != 0 {
		t.Errorf("a program that ended by itself: Signal = %d; want 0", got)
	}
	if got := Signal(nil); got != 0 {
		t.Errorf("Signal(nil) = %d", got)
	}
}

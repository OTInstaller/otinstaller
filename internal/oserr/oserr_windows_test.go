package oserr

import (
	"fmt"
	"io/fs"
	"syscall"
	"testing"
)

func TestReason(t *testing.T) {
	for n, want := range map[syscall.Errno]string{5: Permission, 32: InUse, 112: DiskFull, 193: BadProgram, 225: Blocked, 2: ""} {
		err := fmt.Errorf("unpacking: %w", &fs.PathError{Op: "open", Path: `C:\x`, Err: n})
		if got := Reason(err); got != want {
			t.Errorf("Reason(errno %d) = %q; want %q", n, got, want)
		}
	}
}

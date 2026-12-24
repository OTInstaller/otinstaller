// Package oserr reads what an operating system's error number and a
// process's exit say went wrong, in one word of ot's own.
package oserr

import (
	"errors"
	"os/exec"
	"syscall"
)

// The words Reason answers with. Each is also the kind a usage report names.
const (
	Permission = "permission"  // a file or directory may not be used
	InUse      = "in_use"      // a file is held open by a running program
	DiskFull   = "disk_full"   // no space left
	Blocked    = "blocked"     // antivirus software or a policy refused the file
	BadProgram = "bad_program" // the file is not a program this system can start
)

// Reason names what the operating system refused, or "" when err holds no
// error number or one that has no word here.
func Reason(err error) string {
	var n syscall.Errno
	if !errors.As(err, &n) {
		return ""
	}
	return reasons[n]
}

// Signal is the signal that ended a program, or 0 if it ended by itself.
func Signal(err error) int {
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ProcessState == nil {
		return 0
	}
	return signalOf(exit.ProcessState)
}

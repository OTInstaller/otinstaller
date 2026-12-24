package oserr

import (
	"os"
	"syscall"
)

var reasons = map[syscall.Errno]string{
	5:    Permission, // ERROR_ACCESS_DENIED
	32:   InUse,      // ERROR_SHARING_VIOLATION
	33:   InUse,      // ERROR_LOCK_VIOLATION
	39:   DiskFull,   // ERROR_HANDLE_DISK_FULL
	112:  DiskFull,   // ERROR_DISK_FULL
	193:  BadProgram, // ERROR_BAD_EXE_FORMAT
	216:  BadProgram, // ERROR_EXE_MACHINE_TYPE_MISMATCH
	225:  Blocked,    // ERROR_VIRUS_INFECTED
	226:  Blocked,    // ERROR_VIRUS_DELETED
	1260: Blocked,    // ERROR_ACCESS_DISABLED_BY_POLICY
	4551: Blocked,    // ERROR_SYSTEM_INTEGRITY_POLICY_VIOLATION
}

// Windows ends programs with an exit code, never a signal.
func signalOf(*os.ProcessState) int { return 0 }

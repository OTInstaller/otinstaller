//go:build !windows

package oserr

import (
	"os"
	"syscall"
)

var reasons = map[syscall.Errno]string{
	syscall.EACCES:  Permission,
	syscall.EPERM:   Permission,
	syscall.EROFS:   Permission,
	syscall.ETXTBSY: InUse,
	syscall.ENOSPC:  DiskFull,
	syscall.EDQUOT:  DiskFull,
	syscall.ENOEXEC: BadProgram,
}

func signalOf(p *os.ProcessState) int {
	if ws, ok := p.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return int(ws.Signal())
	}
	return 0
}

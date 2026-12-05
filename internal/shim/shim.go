// Package shim writes the small launcher scripts in ~/.ot/bin. With that
// directory on PATH, an installed tool can be run by its own name; the shim
// forwards to `ot run`, so ot's checks still apply.
package shim

import (
	"fmt"
	"os"
	"path/filepath"
)

// Path is where the shim for a tool lives.
func Path(dir, tool, goos string) string {
	if goos == "windows" {
		return filepath.Join(dir, tool+".cmd")
	}
	return filepath.Join(dir, tool)
}

// Content is the shim script that forwards to the ot executable.
func Content(otExe, tool, goos string) string {
	if goos == "windows" {
		return fmt.Sprintf("@echo off\r\n\"%s\" run %s -- %%*\r\n", otExe, tool)
	}
	return fmt.Sprintf("#!/bin/sh\nexec \"%s\" run %s -- \"$@\"\n", otExe, tool)
}

// Write creates or replaces the shim for a tool and returns its path.
func Write(dir, otExe, tool, goos string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := Path(dir, tool, goos)
	if err := os.WriteFile(p, []byte(Content(otExe, tool, goos)), 0o755); err != nil {
		return "", err
	}
	return p, nil
}

//go:build !windows

package backend

// savedPathDirs is only meaningful on Windows; elsewhere a new program
// inherits the PATH of the shell that starts it and there is nothing more
// to read.
func savedPathDirs() []string { return nil }

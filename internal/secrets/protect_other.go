//go:build !windows

package secrets

const scheme = "plain"

// Outside Windows the values rely on the key file's 0600 permissions.
func protect(plain []byte) ([]byte, error) { return plain, nil }
func unprotect(enc []byte) ([]byte, error) { return enc, nil }

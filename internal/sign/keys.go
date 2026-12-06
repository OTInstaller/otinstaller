package sign

import (
	"errors"
	"fmt"
	"os"
)

// The files of a release that carry its integrity: the SHA-256 of every
// archive, and the signature over that list.
const (
	ChecksumsFile = "checksums.txt"
	SignatureFile = "checksums.txt.minisig"
)

// releaseKeys are the public keys a release of ot may be signed with. A copy
// of ot accepts an update only if its checksum list is signed by one of them.
//
// The first line is the key releases are signed with now; the website shows
// it to people who check a download by hand.
//
// To change the key, add the new one as a second line and keep signing with
// the first until the copies of ot that know only that one have had time to
// update. Then move the new key to the top and sign with it, and later drop
// the old line. A key made with `go run ./tools/release -genkey <file>`
// prints the line to add.
//
// install.sh and install.ps1 hold the first key as well, to check a release
// with minisign. A test fails until they are changed with it.
var releaseKeys = []string{
	"RWT5VeoBBywTMPow0Dc/4CeS6sNoV1/a07J2ULzLbgLqtLK4JDfQcnTs", // 2026-12, first key
}

// ReleaseKeys returns the trusted release keys.
func ReleaseKeys() []PublicKey {
	keys := make([]PublicKey, 0, len(releaseKeys))
	for _, line := range releaseKeys {
		k, err := ParsePublicKey(line)
		if err != nil {
			// A key that does not parse is a mistake in this file, found by the tests.
			panic(fmt.Sprintf("internal/sign/keys.go: %q: %v", line, err))
		}
		keys = append(keys, k)
	}
	return keys
}

// ReleaseComment is the comment signed along with a version's checksum
// list. It ties the signature to that version, so the files of an older
// release cannot be passed off as a newer one.
func ReleaseComment(version string) string {
	return "ot " + version + " " + ChecksumsFile
}

// VerifyRelease checks the signature on the checksum list of one version
// against keys.
func VerifyRelease(keys []PublicKey, version string, checksums, signature []byte) error {
	comment, err := Verify(keys, checksums, signature)
	if err != nil {
		return err
	}
	if comment != ReleaseComment(version) {
		return errors.New("the signature is for another release: it says \"" + comment + "\"")
	}
	return nil
}

// LoadSecretKey reads a secret key file and refuses a key whose signatures
// a copy of ot built from this source would not accept.
func LoadSecretKey(path string) (SecretKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return SecretKey{}, err
	}
	key, err := ParseSecretKey(string(data))
	if err != nil {
		return SecretKey{}, fmt.Errorf("%s: %w", path, err)
	}
	for _, trusted := range ReleaseKeys() {
		if trusted.String() == key.Public().String() {
			return key, nil
		}
	}
	return SecretKey{}, fmt.Errorf("the key in %s is not listed in internal/sign/keys.go, so ot would reject what it signs; its public key is %s", path, key.Public())
}

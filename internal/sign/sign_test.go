package sign

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newKey(t *testing.T) SecretKey {
	t.Helper()
	k, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestSignAndVerify(t *testing.T) {
	key := newKey(t)
	msg := []byte("abc123  ot_1.0.0_linux_amd64.tar.gz\n")
	sig, err := Sign(key, msg, "ot 1.0.0 checksums.txt")
	if err != nil {
		t.Fatal(err)
	}
	comment, err := Verify([]PublicKey{key.Public()}, msg, sig)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if comment != "ot 1.0.0 checksums.txt" {
		t.Errorf("comment = %q", comment)
	}
	// Windows line endings in the signature file make no difference.
	if _, err := Verify([]PublicKey{key.Public()}, msg, bytes.ReplaceAll(sig, []byte("\n"), []byte("\r\n"))); err != nil {
		t.Errorf("Verify with CRLF: %v", err)
	}
}

func TestVerifyRejects(t *testing.T) {
	key, other := newKey(t), newKey(t)
	msg := []byte("the checksum list")
	sig, err := Sign(key, msg, "ot 1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	keys := []PublicKey{key.Public()}
	lines := strings.Split(strings.TrimSpace(string(sig)), "\n")

	// The same key id over another key: a forger who copies the id.
	forger := other
	forger.ID = key.ID
	forged, err := Sign(forger, msg, "ot 1.0.0")
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]struct {
		keys []PublicKey
		msg  []byte
		sig  []byte
	}{
		"a changed file":           {keys, []byte("the checksum list, edited"), sig},
		"a changed comment":        {keys, msg, []byte(strings.Replace(string(sig), "ot 1.0.0", "ot 9.9.9", 1))},
		"another key":              {[]PublicKey{other.Public()}, msg, sig},
		"no keys":                  {nil, msg, sig},
		"a forged key id":          {keys, msg, forged},
		"an empty signature":       {keys, msg, nil},
		"a truncated signature":    {keys, msg, []byte(strings.Join(lines[:2], "\n"))},
		"a signature that is HTML": {keys, msg, []byte("<!doctype html><title>Page not found</title>")},
	}
	for name, c := range cases {
		if _, err := Verify(c.keys, c.msg, c.sig); err == nil {
			t.Errorf("%s: Verify accepted it", name)
		}
	}
	if _, err := Verify([]PublicKey{other.Public()}, msg, sig); !errors.Is(err, ErrUntrusted) {
		t.Errorf("another key: err = %v; want ErrUntrusted", err)
	}
}

func TestKeyFilesRoundTrip(t *testing.T) {
	key := newKey(t)
	pub, err := ParsePublicKey(key.Public().File())
	if err != nil {
		t.Fatal(err)
	}
	if pub.String() != key.Public().String() {
		t.Errorf("public key changed: %s != %s", pub, key.Public())
	}
	if one, err := ParsePublicKey(key.Public().String()); err != nil || one.String() != pub.String() {
		t.Errorf("the bare line did not parse: %v", err)
	}
	sec, err := ParseSecretKey(key.File())
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("x")
	sig, err := Sign(sec, msg, "c")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify([]PublicKey{pub}, msg, sig); err != nil {
		t.Errorf("a reloaded key does not verify: %v", err)
	}
	// A public key is not a secret key, and the other way round.
	if _, err := ParseSecretKey(key.Public().File()); err == nil {
		t.Error("ParseSecretKey accepted a public key")
	}
	if _, err := ParsePublicKey(key.File()); err == nil {
		t.Error("ParsePublicKey accepted a secret key")
	}
}

func TestSignRefusesAMultiLineComment(t *testing.T) {
	if _, err := Sign(newKey(t), []byte("x"), "one\ntwo"); err == nil {
		t.Error("Sign accepted a comment with a line break")
	}
}

// A signature made by minisign itself (0.11, `minisign -S -l`), so that the
// format stays the one minisign reads and writes.
func TestVerifyMinisignVector(t *testing.T) {
	if minisignPublicKey == "" {
		t.Skip("no minisign test vector recorded")
	}
	pub, err := ParsePublicKey(minisignPublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify([]PublicKey{pub}, []byte(minisignMessage), []byte(minisignSignature)); err != nil {
		t.Errorf("Verify: %v", err)
	}
}

func TestReleaseKeysParse(t *testing.T) {
	if len(ReleaseKeys()) == 0 {
		t.Fatal("no release key is listed, so no update could ever be accepted")
	}
}

// The install scripts check a release with minisign where it is installed.
// They hold the key themselves, and compare the signature's comment with the
// version they asked for, so both must be what this package writes.
func TestInstallScriptsCheckTheReleaseKey(t *testing.T) {
	for _, c := range []struct{ file, key, comment string }{
		{"install.sh", `KEY="` + releaseKeys[0] + `"`, `"` + ReleaseComment("$VERSION") + `"`},
		{"install.ps1", `$key = '` + releaseKeys[0] + `'`, `"` + ReleaseComment("$version") + `"`},
	} {
		script, err := os.ReadFile(filepath.Join("..", "..", c.file))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(script, []byte(c.key)) {
			t.Errorf("%s does not hold the key releases are signed with; it needs the line %s", c.file, c.key)
		}
		if !bytes.Contains(script, []byte(c.comment)) {
			t.Errorf("%s does not compare the signature's comment with %s, so it would accept the signature of another release", c.file, c.comment)
		}
	}
}

func TestVerifyReleaseIsTiedToTheVersion(t *testing.T) {
	key := newKey(t)
	keys := []PublicKey{key.Public()}
	sums := []byte("abc  ot_1.0.0_linux_amd64.tar.gz\n")
	sig, err := Sign(key, sums, ReleaseComment("1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyRelease(keys, "1.0.0", sums, sig); err != nil {
		t.Errorf("VerifyRelease: %v", err)
	}
	// The files of 1.0.0 offered as 2.0.0 are refused.
	if err := VerifyRelease(keys, "2.0.0", sums, sig); err == nil {
		t.Error("VerifyRelease accepted an old release under a new version")
	}
}

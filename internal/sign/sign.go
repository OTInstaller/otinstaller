// Package sign makes and checks the signature on a release's checksum list.
//
// The files are in minisign's format, in its original mode where the
// Ed25519 signature is made over the file itself, so anyone can check a
// release without ot:
//
//	minisign -Vm checksums.txt -P <public key>
//
// Only the standard library is used. The secret key file is ot's own and is
// not encrypted; minisign cannot read it.
package sign

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// algorithm marks a public key or a signature as Ed25519 over the message
// itself, as minisign writes it. secretMark is ot's own, so that a public
// key file can never be read as a secret key: both hold 32 bytes.
const (
	algorithm  = "Ed"
	secretMark = "ek"
)

const (
	untrusted = "untrusted comment: "
	trusted   = "trusted comment: "
)

// PublicKey is a key that release signatures are checked against.
type PublicKey struct {
	// ID names the key inside a signature, so the right key is tried.
	ID  [8]byte
	Key ed25519.PublicKey
}

// SecretKey signs releases.
type SecretKey struct {
	ID  [8]byte
	Key ed25519.PrivateKey
}

// Public returns the key that checks what s signs.
func (s SecretKey) Public() PublicKey {
	return PublicKey{ID: s.ID, Key: s.Key.Public().(ed25519.PublicKey)}
}

// Generate makes a new key pair.
func Generate() (SecretKey, error) {
	var s SecretKey
	if _, err := rand.Read(s.ID[:]); err != nil {
		return s, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return s, err
	}
	s.Key = priv
	return s, nil
}

// lastLine returns the last non-empty line that is not a comment: the line
// of a key file that holds the key.
func lastLine(text string) string {
	var found string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, untrusted) {
			found = l
		}
	}
	return found
}

// decode reads a base64 field of the form mark, key id, body.
func decode(field, mark string, bodyLen int, what string) (id [8]byte, body []byte, err error) {
	raw, err := base64.StdEncoding.DecodeString(field)
	if err != nil {
		return id, nil, fmt.Errorf("%s is not base64: %w", what, err)
	}
	if len(raw) != 2+8+bodyLen {
		return id, nil, fmt.Errorf("%s has the wrong length", what)
	}
	if string(raw[:2]) != mark {
		return id, nil, fmt.Errorf("%s is of a kind ot does not read here", what)
	}
	copy(id[:], raw[2:10])
	return id, raw[10:], nil
}

func encode(mark string, id [8]byte, body []byte) string {
	raw := append([]byte(mark), id[:]...)
	return base64.StdEncoding.EncodeToString(append(raw, body...))
}

// ParsePublicKey reads a public key: the one base64 line, or a whole
// minisign public key file.
func ParsePublicKey(text string) (PublicKey, error) {
	id, body, err := decode(lastLine(text), algorithm, ed25519.PublicKeySize, "the public key")
	if err != nil {
		return PublicKey{}, err
	}
	return PublicKey{ID: id, Key: ed25519.PublicKey(body)}, nil
}

// String is the one line that identifies the key, as minisign prints it.
func (p PublicKey) String() string { return encode(algorithm, p.ID, p.Key) }

// File is the public key as a file minisign reads with -p.
func (p PublicKey) File() string {
	return fmt.Sprintf("%sot release signing key %X\n%s\n", untrusted, p.ID, p)
}

// ParseSecretKey reads a secret key file written by SecretKey.File.
func ParseSecretKey(text string) (SecretKey, error) {
	id, seed, err := decode(lastLine(text), secretMark, ed25519.SeedSize, "the secret key")
	if err != nil {
		return SecretKey{}, err
	}
	return SecretKey{ID: id, Key: ed25519.NewKeyFromSeed(seed)}, nil
}

// File is the secret key as a file. It is not encrypted: keep it where only
// the person who releases ot can read it.
func (s SecretKey) File() string {
	return fmt.Sprintf("%sot release SECRET key %X. Not encrypted: keep it private.\n%s\n", untrusted, s.ID, encode(secretMark, s.ID, s.Key.Seed()))
}

// Sign returns the signature file for message. The comment is signed too,
// so it can say which release the signature belongs to. It must be one line.
func Sign(key SecretKey, message []byte, comment string) ([]byte, error) {
	if strings.ContainsAny(comment, "\r\n") {
		return nil, errors.New("a signature comment must be one line")
	}
	sig := ed25519.Sign(key.Key, message)
	global := ed25519.Sign(key.Key, append(append([]byte(nil), sig...), comment...))
	var b bytes.Buffer
	fmt.Fprintf(&b, "%ssignature from ot release key %X\n%s\n", untrusted, key.ID, encode(algorithm, key.ID, sig))
	fmt.Fprintf(&b, "%s%s\n%s\n", trusted, comment, base64.StdEncoding.EncodeToString(global))
	return b.Bytes(), nil
}

// ErrUntrusted is returned when a signature was made with a key that is
// not one of the trusted ones.
var ErrUntrusted = errors.New("the signature was made with a key ot does not trust")

// Verify checks that signature is a valid signature of message by one of
// keys, and returns the signed comment. Any failure is an error: there is
// no partial result.
func Verify(keys []PublicKey, message, signature []byte) (comment string, err error) {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(string(signature)), "\r\n", "\n"), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], untrusted) || !strings.HasPrefix(lines[2], trusted) {
		return "", errors.New("this is not a signature file")
	}
	id, sig, err := decode(strings.TrimSpace(lines[1]), algorithm, ed25519.SignatureSize, "the signature")
	if err != nil {
		return "", err
	}
	comment = strings.TrimPrefix(lines[2], trusted)
	global, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[3]))
	if err != nil || len(global) != ed25519.SignatureSize {
		return "", errors.New("the signature of the comment is damaged")
	}
	for _, k := range keys {
		if k.ID != id || len(k.Key) != ed25519.PublicKeySize {
			continue
		}
		if !ed25519.Verify(k.Key, message, sig) {
			return "", errors.New("the signature does not match the file")
		}
		if !ed25519.Verify(k.Key, append(append([]byte(nil), sig...), comment...), global) {
			return "", errors.New("the signature's comment was changed after signing")
		}
		return comment, nil
	}
	return "", ErrUntrusted
}

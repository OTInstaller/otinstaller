// Package secrets stores the API keys that tools read from environment
// variables, so users set a key once instead of exporting it in every shell.
//
// On Windows each value is encrypted with DPAPI, which ties it to the
// user's login. On other systems the file is plain text readable only by
// its owner (mode 0600), the same protection as ~/.netrc or ~/.aws.
package secrets

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
)

type file struct {
	Version int               `json:"version"`
	Scheme  string            `json:"scheme"`
	Keys    map[string]string `json:"keys"`
}

// Store is the key file.
type Store struct {
	path string
	f    file
}

var nameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// ValidName reports whether name can be an environment variable ot stores.
func ValidName(name string) bool { return nameRE.MatchString(name) }

// Open reads the key file; a missing file is an empty store.
func Open(path string) (*Store, error) {
	s := &Store{path: path, f: file{Version: 1, Scheme: scheme, Keys: map[string]string{}}}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &s.f); err != nil {
		return nil, fmt.Errorf("key file %s is corrupt: %w", path, err)
	}
	if s.f.Keys == nil {
		s.f.Keys = map[string]string{}
	}
	if s.f.Scheme != scheme {
		return nil, fmt.Errorf("key file %s was written on another system (%s) and cannot be read here; delete it and set the keys again", path, s.f.Scheme)
	}
	return s, nil
}

// Set stores a value.
func (s *Store) Set(name, value string) error {
	if !ValidName(name) {
		return fmt.Errorf("%q is not a valid name: use capitals, digits and underscores, such as SHODAN_API_KEY", name)
	}
	if value == "" {
		return errors.New("the value is empty")
	}
	enc, err := protect([]byte(value))
	if err != nil {
		return err
	}
	s.f.Keys[name] = base64.StdEncoding.EncodeToString(enc)
	return s.save()
}

// Get returns a stored value.
func (s *Store) Get(name string) (string, bool, error) {
	enc, ok := s.f.Keys[name]
	if !ok {
		return "", false, nil
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", false, fmt.Errorf("stored value for %s is corrupt", name)
	}
	plain, err := unprotect(raw)
	if err != nil {
		return "", false, fmt.Errorf("cannot decrypt %s: %w", name, err)
	}
	return string(plain), true, nil
}

// Has reports whether a value is stored, without decrypting it.
func (s *Store) Has(name string) bool {
	_, ok := s.f.Keys[name]
	return ok
}

// Delete removes a value and reports whether it existed.
func (s *Store) Delete(name string) (bool, error) {
	if _, ok := s.f.Keys[name]; !ok {
		return false, nil
	}
	delete(s.f.Keys, name)
	return true, s.save()
}

// Names lists the stored names, sorted.
func (s *Store) Names() []string {
	names := make([]string, 0, len(s.f.Keys))
	for n := range s.f.Keys {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (s *Store) save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.f, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

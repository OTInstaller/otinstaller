package secrets

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "sk-very-secret-value"
	if err := s.Set("SHODAN_API_KEY", secret); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("OTHER_KEY", "x"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("EMPTY", ""); err == nil {
		t.Error("Set accepted an empty value")
	}

	// A fresh Open must read back what was written.
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok, err := s.Get("SHODAN_API_KEY"); err != nil || !ok || v != secret {
		t.Errorf("Get = %q, %v, %v", v, ok, err)
	}
	if _, ok, _ := s.Get("MISSING"); ok {
		t.Error("Get reported a value that was never set")
	}
	if got := s.Names(); len(got) != 2 || got[0] != "OTHER_KEY" {
		t.Errorf("Names = %v", got)
	}

	if scheme == "dpapi" {
		raw, _ := os.ReadFile(path)
		if bytes.Contains(raw, []byte(secret)) {
			t.Error("the key file contains the secret in plain text")
		}
	}

	if ok, err := s.Delete("SHODAN_API_KEY"); !ok || err != nil {
		t.Errorf("Delete = %v, %v", ok, err)
	}
	if ok, _ := s.Delete("SHODAN_API_KEY"); ok {
		t.Error("Delete reported removing a key twice")
	}
}

func TestSetRejectsBadNames(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "keys.json"))
	for _, name := range []string{"", "lower", "1ABC", "A-B", "A B", "PATH=x"} {
		if err := s.Set(name, "v"); err == nil {
			t.Errorf("Set accepted the name %q", name)
		}
	}
}

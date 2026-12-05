package registry

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/otinstaller/otinstaller/internal/sign"
)

func newKey(t *testing.T) sign.SecretKey {
	t.Helper()
	k, err := sign.Generate()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// published makes a signed index: the built-in manifests with sherlock
// moved to another version, one tool added and, if unreadable is set, one
// manifest that uses a field this copy of ot does not know.
func published(t *testing.T, key sign.SecretKey, serial int64, unreadable bool) (data, sig []byte) {
	t.Helper()
	m, err := BuiltinManifests()
	if err != nil {
		t.Fatal(err)
	}
	sherlock := strings.ReplaceAll(string(m["sherlock"]), "\r\n", "\n")
	moved := strings.Replace(sherlock, "description: ", "description: Moved. ", 1)
	if moved == sherlock {
		t.Fatal("sherlock's manifest has no description line to change")
	}
	m["sherlock"] = []byte(moved)
	m["newtool"] = []byte("name: newtool\ndescription: A tool added after the release.\nhomepage: https://example.com\ncategories: [username]\ninstall:\n  - method: uv\n    package: newtool\n    version: 1.0.0\n    bin: newtool\n")
	data, err = MakeIndex(serial, m)
	if err != nil {
		t.Fatal(err)
	}
	if unreadable {
		// Written into the JSON by hand: MakeIndex itself refuses it.
		data = []byte(strings.Replace(string(data), `"tools": {`, `"tools": {"future": "name: future\nsomething_new: true\n",`, 1))
	}
	sig, err = sign.Sign(key, data, IndexComment(serial))
	if err != nil {
		t.Fatal(err)
	}
	return data, sig
}

func TestVerifyIndex(t *testing.T) {
	key := newKey(t)
	keys := []sign.PublicKey{key.Public()}
	data, sig := published(t, key, 200, false)
	idx, err := VerifyIndex(keys, data, sig)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Serial != 200 || idx.Tools["newtool"] == "" {
		t.Errorf("serial %d, %d tools; want 200 and newtool", idx.Serial, len(idx.Tools))
	}

	// The signed comment must name the serial in the file.
	other, _ := sign.Sign(key, data, IndexComment(300))
	if _, err := VerifyIndex(keys, data, other); err == nil {
		t.Error("accepted an index whose signature names another serial")
	}
	// A changed byte, or another key, is refused.
	changed := []byte(strings.Replace(string(data), "Moved.", "Moved!", 1))
	if _, err := VerifyIndex(keys, changed, sig); err == nil {
		t.Error("accepted a changed index")
	}
	if _, err := VerifyIndex([]sign.PublicKey{newKey(t).Public()}, data, sig); !errors.Is(err, sign.ErrUntrusted) {
		t.Errorf("err = %v; want ErrUntrusted", err)
	}
}

func TestMakeIndexRefusesAManifestUnderAnotherName(t *testing.T) {
	m, _ := BuiltinManifests()
	if _, err := MakeIndex(1, map[string][]byte{"other": m["sherlock"]}); err == nil {
		t.Error("made an index that files sherlock under another name")
	}
}

func TestSaveIndexNeverGoesBack(t *testing.T) {
	key := newKey(t)
	keys := []sign.PublicKey{key.Public()}
	dir := filepath.Join(t.TempDir(), "registry-index")

	data, sig := published(t, key, 200, false)
	if _, changed, err := SaveIndex(dir, keys, data, sig); err != nil || !changed {
		t.Fatalf("first save: changed %v, %v", changed, err)
	}
	if _, changed, err := SaveIndex(dir, keys, data, sig); err != nil || changed {
		t.Errorf("same index again: changed %v, %v; want unchanged", changed, err)
	}
	older, olderSig := published(t, key, 100, false)
	if kept, _, err := SaveIndex(dir, keys, older, olderSig); !errors.Is(err, ErrOlderIndex) || kept.Serial != 200 {
		t.Errorf("older index: err %v; want ErrOlderIndex and 200 kept", err)
	}
	newer, newerSig := published(t, key, 300, false)
	if idx, changed, err := SaveIndex(dir, keys, newer, newerSig); err != nil || !changed || idx.Serial != 300 {
		t.Errorf("newer index: changed %v, %v", changed, err)
	}
	if idx := ReadIndex(dir, keys); idx == nil || idx.Serial != 300 {
		t.Errorf("read back %v; want serial 300", idx)
	}

	// A bad signature is refused and the kept copy stays.
	if _, _, err := SaveIndex(dir, keys, data, newerSig); err == nil {
		t.Error("saved an index with another index's signature")
	}
	// A damaged copy on disk is ignored rather than trusted.
	if err := os.WriteFile(filepath.Join(dir, IndexFile), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if idx := ReadIndex(dir, keys); idx != nil {
		t.Error("used a kept index that no longer matches its signature")
	}
}

func TestLoadUsesANewerIndex(t *testing.T) {
	key := newKey(t)
	data, sig := published(t, key, 200, true)
	idx, err := VerifyIndex([]sign.PublicKey{key.Public()}, data, sig)
	if err != nil {
		t.Fatal(err)
	}
	defer func(old string) { builtinSerial = old }(builtinSerial)

	// Built from source: the built-in manifests only.
	builtinSerial = ""
	r, err := Load("", idx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Get("newtool"); ok || r.Origin().Serial != 0 {
		t.Error("a copy built from source used the published index")
	}

	// A release older than the index uses it.
	builtinSerial = "100"
	r, err = Load("", idx)
	if err != nil {
		t.Fatal(err)
	}
	o := r.Origin()
	if o.Serial != 200 || !slices.Equal(o.Changed, []string{"newtool", "sherlock"}) || !slices.Equal(o.Skipped, []string{"future"}) {
		t.Errorf("origin = %+v; want serial 200, changed newtool and sherlock, skipped future", o)
	}
	if s, _ := r.Get("sherlock"); !strings.HasPrefix(s.Description, "Moved.") {
		t.Errorf("sherlock: %q; want the published manifest", s.Description)
	}

	// A user's own manifest still wins.
	user := t.TempDir()
	m, _ := BuiltinManifests()
	if err := os.WriteFile(filepath.Join(user, "sherlock.yaml"), m["sherlock"], 0o644); err != nil {
		t.Fatal(err)
	}
	r, err = Load(user, idx)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := r.Get("sherlock"); strings.HasPrefix(s.Description, "Moved.") {
		t.Error("the published manifest replaced the user's own")
	}

	// A release newer than the index ignores it.
	builtinSerial = "300"
	r, err = Load("", idx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Get("newtool"); ok {
		t.Error("a release newer than the index used it")
	}
}

package registry

/* The registry published on otinstaller.com.

   Manifests change more often than ot is released: a tool's newer version is
   pinned, a download that moved is fixed, a tool is added. The site publishes
   the whole registry as one file, index.json, signed with the release key,
   and ot keeps the newest copy it has fetched in ~/.ot/registry-index.

   A copy of the index is used only if

     - its signature is made with a key built into this copy of ot, and the
       signed comment names the same serial as the file, so an older index
       cannot be passed off as a newer one;
     - it is newer than the manifests built into ot (its serial is later than
       builtinSerial), so updating ot never leaves an older index in charge;
     - this copy of ot is a release. A copy built from source uses the
       manifests in its source tree.

   A manifest in the index that this copy of ot cannot read, because it uses
   something added in a later release, is skipped and the built-in one kept. */

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/otinstaller/otinstaller/internal/sign"
)

// The files the index is published and kept as.
const (
	IndexFile          = "index.json"
	IndexSignatureFile = "index.json.minisig"
	// DefaultIndexBase is where the index is published.
	DefaultIndexBase = "https://otinstaller.com/registry"
	// MaxIndexSize is far above the real file, so that a wrong answer cannot
	// fill the disk.
	MaxIndexSize = 8 << 20
)

// builtinSerial is when the built-in manifests were made, in seconds since
// 1970: the time of the commit a release is built from. tools/release sets
// it with -ldflags; a copy built from source leaves it empty.
var builtinSerial string

// BuiltinSerial returns builtinSerial as a number, 0 when it is not set.
func BuiltinSerial() int64 {
	n, err := strconv.ParseInt(builtinSerial, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// BuiltinSerialVar is the name tools/release passes to -ldflags -X.
const BuiltinSerialVar = "github.com/otinstaller/otinstaller/internal/registry.builtinSerial"

// Index is the published registry.
type Index struct {
	// Serial is when the index was made, in seconds since 1970. A copy of
	// ot never replaces an index with one whose serial is lower.
	Serial int64 `json:"serial"`
	// Tools maps a tool's name to its manifest, as YAML.
	Tools map[string]string `json:"tools"`
}

// IndexComment is the comment signed with an index. It ties the signature
// to the serial.
func IndexComment(serial int64) string {
	return "ot registry " + strconv.FormatInt(serial, 10)
}

// BuiltinManifests returns the manifest files built into ot, by tool name.
func BuiltinManifests() (map[string][]byte, error) {
	out := map[string][]byte{}
	entries, err := fs.ReadDir(embedded, "manifests")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		data, err := fs.ReadFile(embedded, "manifests/"+e.Name())
		if err != nil {
			return nil, err
		}
		t, err := Parse(data)
		if err != nil {
			return nil, fmt.Errorf("built-in manifest %s: %w", e.Name(), err)
		}
		out[t.Name] = data
	}
	return out, nil
}

// MakeIndex encodes an index of the given manifests. Each must parse.
func MakeIndex(serial int64, manifests map[string][]byte) ([]byte, error) {
	if serial <= 0 {
		return nil, errors.New("an index needs a serial above 0")
	}
	idx := Index{Serial: serial, Tools: map[string]string{}}
	for name, data := range manifests {
		t, err := Parse(data)
		if err != nil {
			return nil, fmt.Errorf("manifest %s: %w", name, err)
		}
		if t.Name != name {
			return nil, fmt.Errorf("manifest %s names the tool %q", name, t.Name)
		}
		idx.Tools[name] = strings.ReplaceAll(string(data), "\r\n", "\n")
	}
	return json.MarshalIndent(idx, "", " ")
}

// VerifyIndex checks an index against its signature and decodes it.
func VerifyIndex(keys []sign.PublicKey, data, signature []byte) (*Index, error) {
	comment, err := sign.Verify(keys, data, signature)
	if err != nil {
		return nil, err
	}
	var idx Index
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&idx); err != nil {
		return nil, fmt.Errorf("the registry index is damaged: %w", err)
	}
	if idx.Serial <= 0 || comment != IndexComment(idx.Serial) {
		return nil, fmt.Errorf("the signature is for another registry index: it says %q", comment)
	}
	return &idx, nil
}

// ErrOlderIndex is returned when a fetched index is older than the one kept.
var ErrOlderIndex = errors.New("the published registry is older than the copy ot already has")

// ReadIndex returns the index kept in dir, or nil when there is none or it
// does not verify.
func ReadIndex(dir string, keys []sign.PublicKey) *Index {
	data, err := os.ReadFile(filepath.Join(dir, IndexFile))
	if err != nil {
		return nil
	}
	sig, err := os.ReadFile(filepath.Join(dir, IndexSignatureFile))
	if err != nil {
		return nil
	}
	idx, err := VerifyIndex(keys, data, sig)
	if err != nil {
		return nil
	}
	return idx
}

// SaveIndex verifies a fetched index and keeps it in dir, unless the one
// already there is newer. It reports whether the kept copy changed.
func SaveIndex(dir string, keys []sign.PublicKey, data, signature []byte) (*Index, bool, error) {
	idx, err := VerifyIndex(keys, data, signature)
	if err != nil {
		return nil, false, err
	}
	if old := ReadIndex(dir, keys); old != nil {
		switch {
		case idx.Serial < old.Serial:
			return old, false, ErrOlderIndex
		case idx.Serial == old.Serial:
			return old, false, nil
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, false, err
	}
	// Each file is replaced whole. Should ot stop between the two, the pair
	// does not verify and is ignored until the next fetch.
	if err := writeAtomic(filepath.Join(dir, IndexSignatureFile), signature); err != nil {
		return nil, false, err
	}
	if err := writeAtomic(filepath.Join(dir, IndexFile), data); err != nil {
		return nil, false, err
	}
	return idx, true, nil
}

func writeAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		os.Remove(f.Name())
		return err
	}
	return nil
}

// UsesIndex reports whether a copy of ot with these built-in manifests uses
// idx in place of them.
func UsesIndex(idx *Index) bool {
	b := BuiltinSerial()
	return idx != nil && b > 0 && idx.Serial > b
}

// Origin says where the registry's manifests came from.
type Origin struct {
	// Serial is the serial of the index in use, or 0 for the built-in set.
	Serial int64
	// Changed are the tools whose manifest the index changed or added.
	Changed []string
	// Skipped are the tools whose manifest in the index this copy of ot
	// cannot read; the built-in manifest is used for them.
	Skipped []string
}

// apply puts the manifests of an index over the built-in ones.
func (r *Registry) apply(idx *Index) {
	r.source.Serial = idx.Serial
	names := make([]string, 0, len(idx.Tools))
	for name := range idx.Tools {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t, err := Parse([]byte(idx.Tools[name]))
		if err != nil || t.Name != name {
			r.source.Skipped = append(r.source.Skipped, name)
			continue
		}
		if old, ok := r.tools[name]; !ok || !sameTool(old, t) {
			r.source.Changed = append(r.source.Changed, name)
		}
		r.tools[name] = t
	}
}

func sameTool(a, b *Tool) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

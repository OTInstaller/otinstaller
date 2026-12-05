package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/sign"
)

func TestPublishIndex(t *testing.T) {
	key, err := sign.Generate()
	if err != nil {
		t.Fatal(err)
	}
	keys := []sign.PublicKey{key.Public()}
	dir := filepath.Join(t.TempDir(), "registry")
	read := func() *registry.Index {
		t.Helper()
		return registry.ReadIndex(dir, keys)
	}

	// With the key: a new index of this tree's manifests.
	o := indexOpts{
		keyPath: "release.key",
		loadKey: func(string) (sign.SecretKey, error) { return key, nil },
		keys:    keys,
		now:     func() time.Time { return time.Unix(1_800_000_000, 0) },
	}
	if _, err := publishIndex(context.Background(), dir, o); err != nil {
		t.Fatal(err)
	}
	idx := read()
	if idx == nil || idx.Serial != 1_800_000_000 || idx.Tools["sherlock"] == "" {
		t.Fatalf("published %+v; want serial 1800000000 with sherlock", idx)
	}
	data, _ := os.ReadFile(filepath.Join(dir, registry.IndexFile))
	sig, _ := os.ReadFile(filepath.Join(dir, registry.IndexSignatureFile))

	// Without it: the live index, checked, published again.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registry/index.json":
			w.Write(data)
		case "/registry/index.json.minisig":
			w.Write(sig)
		case "/bad/index.json":
			w.Write([]byte(strings.Replace(string(data), "sherlock", "sherlocK", 1)))
		case "/bad/index.json.minisig":
			w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	carry := indexOpts{carryFrom: srv.URL + "/registry", keys: keys, http: srv.Client()}
	what, err := publishIndex(context.Background(), dir, carry)
	if err != nil || !strings.Contains(what, "kept the live") {
		t.Fatalf("carry: %q, %v", what, err)
	}
	if idx := read(); idx == nil || idx.Serial != 1_800_000_000 {
		t.Errorf("carried %+v; want the live index", idx)
	}

	// A live index that does not verify is not published again.
	carry.carryFrom = srv.URL + "/bad"
	if _, err := publishIndex(context.Background(), dir, carry); err == nil {
		t.Error("published a live index that does not match its signature")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("left the earlier index in place after a failure")
	}

	// A key ot does not trust is refused before anything is written.
	o.keys = []sign.PublicKey{}
	if _, err := publishIndex(context.Background(), dir, o); err == nil {
		t.Error("published an index ot would refuse")
	}
}

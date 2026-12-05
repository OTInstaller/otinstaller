package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

// releaseFiles are the files of one release: two archives, their checksum
// list and, if key is given, its signature.
func releaseFiles(t *testing.T, version string, key *sign.SecretKey) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	var sums strings.Builder
	for _, name := range []string{"ot_" + version + "_linux_amd64.tar.gz", "ot_" + version + "_windows_amd64.zip"} {
		body := []byte("archive " + name)
		files[name] = body
		h := sha256.Sum256(body)
		sums.WriteString(hex.EncodeToString(h[:]) + "  " + name + "\n")
	}
	files[sign.ChecksumsFile] = []byte(sums.String())
	if key != nil {
		sig, err := sign.Sign(*key, files[sign.ChecksumsFile], sign.ReleaseComment(version))
		if err != nil {
			t.Fatal(err)
		}
		files[sign.SignatureFile] = sig
	}
	return files
}

func writeDist(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// tools/release also writes package manifests here; they are not served.
	os.MkdirAll(filepath.Join(dir, "packaging"), 0o755)
	return dir
}

// liveSite serves a /releases tree: path to body.
func liveSite(t *testing.T, tree map[string][]byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := tree[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte("<!doctype html><title>Page not found</title>"))
			return
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func under(dir string, files map[string][]byte, tree map[string][]byte) {
	for name, body := range files {
		tree["/"+dir+"/"+name] = body
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestPublishKeepsEarlierReleases(t *testing.T) {
	key := newKey(t)
	keys := []sign.PublicKey{key.Public()}
	// The live site has an unsigned release from before signing, and a signed one.
	tree := map[string][]byte{"/versions.txt": []byte("0.3.0\n0.2.0\n"), "/latest.txt": []byte("0.3.0\n")}
	under("v0.2.0", releaseFiles(t, "0.2.0", nil), tree)
	under("v0.3.0", releaseFiles(t, "0.3.0", &key), tree)

	out := filepath.Join(t.TempDir(), "releases")
	files, kept, err := publishReleases(context.Background(), out, releaseOpts{
		dist: writeDist(t, releaseFiles(t, "0.4.0", &key)), version: "0.4.0",
		carryFrom: liveSite(t, tree), keys: keys, http: http.DefaultClient,
	})
	if err != nil {
		t.Fatalf("publishReleases: %v", err)
	}
	if files != 4 || strings.Join(kept, ",") != "0.3.0,0.2.0" {
		t.Errorf("files = %d, kept = %v", files, kept)
	}
	if got := read(t, filepath.Join(out, "latest.txt")); got != "0.4.0\n" {
		t.Errorf("latest.txt = %q", got)
	}
	if got := read(t, filepath.Join(out, "versions.txt")); got != "0.4.0\n0.3.0\n0.2.0\n" {
		t.Errorf("versions.txt = %q", got)
	}
	if pub, err := sign.ParsePublicKey(read(t, filepath.Join(out, "minisign.pub"))); err != nil || pub.String() != key.Public().String() {
		t.Errorf("minisign.pub is not the signing key: %v", err)
	}
	for _, v := range []string{"0.2.0", "0.3.0", "0.4.0"} {
		for name, body := range releaseFiles(t, v, nil) {
			if got := read(t, filepath.Join(out, "v"+v, name)); got != string(body) {
				t.Errorf("v%s/%s was not published as it was", v, name)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(out, "v0.3.0", sign.SignatureFile)); err != nil {
		t.Error("the signature of 0.3.0 was not kept")
	}
	if _, err := os.Stat(filepath.Join(out, "v0.2.0", sign.SignatureFile)); err == nil {
		t.Error("0.2.0 gained a signature file it never had")
	}
}

func TestPublishFromASiteWithoutAVersionList(t *testing.T) {
	key := newKey(t)
	// The site as it is today: latest.txt and one unsigned release.
	tree := map[string][]byte{"/latest.txt": []byte("0.2.0\n")}
	under("v0.2.0", releaseFiles(t, "0.2.0", nil), tree)
	out := filepath.Join(t.TempDir(), "releases")
	_, kept, err := publishReleases(context.Background(), out, releaseOpts{
		dist: writeDist(t, releaseFiles(t, "0.3.0", &key)), version: "0.3.0",
		carryFrom: liveSite(t, tree), keys: []sign.PublicKey{key.Public()}, http: http.DefaultClient,
	})
	if err != nil || strings.Join(kept, ",") != "0.2.0" {
		t.Fatalf("kept = %v, err = %v", kept, err)
	}

	// A site with no releases at all, and a publish that asks for none.
	for name, from := range map[string]string{"an empty site": liveSite(t, map[string][]byte{}), "-carry=false": ""} {
		_, kept, err := publishReleases(context.Background(), filepath.Join(t.TempDir(), "releases"), releaseOpts{
			dist: writeDist(t, releaseFiles(t, "0.3.0", &key)), version: "0.3.0",
			carryFrom: from, keys: []sign.PublicKey{key.Public()}, http: http.DefaultClient,
		})
		if err != nil || len(kept) != 0 {
			t.Errorf("%s: kept = %v, err = %v", name, kept, err)
		}
	}
}

func TestPublishRefuses(t *testing.T) {
	key, other := newKey(t), newKey(t)
	keys := []sign.PublicKey{key.Public()}
	good := func() map[string][]byte { return releaseFiles(t, "0.4.0", &key) }
	liveWith := func(change func(tree map[string][]byte)) string {
		tree := map[string][]byte{"/versions.txt": []byte("0.3.0\n")}
		under("v0.3.0", releaseFiles(t, "0.3.0", &key), tree)
		change(tree)
		return liveSite(t, tree)
	}
	empty := liveSite(t, map[string][]byte{})

	cases := map[string]struct {
		dist map[string][]byte
		from string
		want string
	}{
		"an unsigned release":             {releaseFiles(t, "0.4.0", nil), empty, "not signed"},
		"a release signed by another key": {releaseFiles(t, "0.4.0", &other), empty, "does not trust"},
		"a release signed for another version": {func() map[string][]byte {
			f := good()
			sig, _ := sign.Sign(key, f[sign.ChecksumsFile], sign.ReleaseComment("0.3.9"))
			f[sign.SignatureFile] = sig
			return f
		}(), empty, "another release"},
		"an archive that does not match the list": {func() map[string][]byte {
			f := good()
			f["ot_0.4.0_linux_amd64.tar.gz"] = []byte("rebuilt after the list was written")
			return f
		}(), empty, "does not match"},
		"a file of another version": {func() map[string][]byte {
			f := good()
			f["ot_0.3.0_linux_amd64.tar.gz"] = []byte("left over")
			return f
		}(), empty, "not part of release"},
		"an earlier release that changed on the live site": {good(), liveWith(func(tree map[string][]byte) {
			tree["/v0.3.0/ot_0.3.0_linux_amd64.tar.gz"] = []byte("swapped")
		}), "does not match"},
		"an earlier release whose list names a file elsewhere": {good(), liveWith(func(tree map[string][]byte) {
			tree["/v0.3.0/"+sign.ChecksumsFile] = []byte(strings.Repeat("a", 64) + "  ../../../index.html\n")
		}), "not an archive"},
		"an earlier release that is missing": {good(), liveWith(func(tree map[string][]byte) {
			delete(tree, "/v0.3.0/"+sign.ChecksumsFile)
		}), "-carry=false"},
		"a live site that cannot be reached": {good(), "http://127.0.0.1:1", "-carry=false"},
	}
	for name, c := range cases {
		_, _, err := publishReleases(context.Background(), filepath.Join(t.TempDir(), "releases"), releaseOpts{
			dist: writeDist(t, c.dist), version: "0.4.0", carryFrom: c.from, keys: keys, http: http.DefaultClient,
		})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v; want one mentioning %q", name, err, c.want)
		}
	}

	// -allow-unsigned publishes an unsigned release, and no key file with it.
	out := filepath.Join(t.TempDir(), "releases")
	if _, _, err := publishReleases(context.Background(), out, releaseOpts{
		dist: writeDist(t, releaseFiles(t, "0.4.0", nil)), version: "0.4.0", allowUnsigned: true, keys: keys, http: http.DefaultClient,
	}); err != nil {
		t.Errorf("-allow-unsigned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "minisign.pub")); err == nil {
		t.Error("an unsigned release was published with a key file")
	}
}

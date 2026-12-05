package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/otinstaller/otinstaller/internal/sign"
)

// site is a release site held in memory: path to body.
type site map[string][]byte

func (s site) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := s[r.URL.Path]
		if !ok {
			// Like the real site: a missing file is an HTML page with status 404.
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte("<!doctype html><title>Page not found</title>"))
			return
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func tarGz(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	tw.Write(content)
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func zipOf(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(content)
	zw.Close()
	return buf.Bytes()
}

func sumLine(archive string, data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:]) + "  " + archive + "\n"
}

// release publishes one signed version for linux/amd64 and windows/amd64.
func release(t *testing.T, s site, key sign.SecretKey, version string) {
	t.Helper()
	linux := tarGz(t, "ot", []byte("ot "+version+" for linux"))
	windows := zipOf(t, "ot.exe", []byte("ot "+version+" for windows"))
	lin, win := "ot_"+version+"_linux_amd64.tar.gz", "ot_"+version+"_windows_amd64.zip"
	sums := []byte(sumLine(lin, linux) + sumLine(win, windows))
	sig, err := sign.Sign(key, sums, sign.ReleaseComment(version))
	if err != nil {
		t.Fatal(err)
	}
	dir := "/v" + version + "/"
	s[dir+lin], s[dir+win] = linux, windows
	s[dir+sign.ChecksumsFile], s[dir+sign.SignatureFile] = sums, sig
	s["/latest.txt"] = []byte(version + "\n")
}

func newKey(t *testing.T) sign.SecretKey {
	t.Helper()
	k, err := sign.Generate()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func updater(srv *httptest.Server, key sign.SecretKey, goos string) *Updater {
	return &Updater{Base: srv.URL, HTTP: srv.Client(), Keys: []sign.PublicKey{key.Public()}, OS: goos, Arch: "amd64"}
}

func TestFetchVerifiesAndUnpacks(t *testing.T) {
	key := newKey(t)
	s := site{}
	release(t, s, key, "1.2.0")
	srv := s.serve(t)

	for goos, want := range map[string]string{"linux": "ot 1.2.0 for linux", "windows": "ot 1.2.0 for windows"} {
		u := updater(srv, key, goos)
		latest, err := u.Latest(context.Background())
		if err != nil || latest != "1.2.0" {
			t.Fatalf("Latest = %q, %v", latest, err)
		}
		bin, err := u.Fetch(context.Background(), latest, t.TempDir())
		if err != nil {
			t.Fatalf("%s: Fetch: %v", goos, err)
		}
		got, _ := os.ReadFile(bin)
		if string(got) != want {
			t.Errorf("%s: unpacked %q; want %q", goos, got, want)
		}
	}
}

func TestFetchRefuses(t *testing.T) {
	key, other := newKey(t), newKey(t)
	const v = "1.2.0"
	dir := "/v" + v + "/"
	archive := dir + "ot_" + v + "_linux_amd64.tar.gz"

	cases := map[string]struct {
		change func(t *testing.T, s site)
		want   string
	}{
		"a changed archive": {func(t *testing.T, s site) { s[archive] = tarGz(t, "ot", []byte("something else")) }, "checksum mismatch"},
		"a checksum list changed to match a changed archive": {func(t *testing.T, s site) {
			evil := tarGz(t, "ot", []byte("something else"))
			s[archive] = evil
			s[dir+sign.ChecksumsFile] = []byte(sumLine("ot_"+v+"_linux_amd64.tar.gz", evil))
		}, "signature"},
		"a signature by another key": {func(t *testing.T, s site) {
			sig, _ := sign.Sign(other, s[dir+sign.ChecksumsFile], sign.ReleaseComment(v))
			s[dir+sign.SignatureFile] = sig
		}, "does not trust"},
		"no signature": {func(t *testing.T, s site) { delete(s, dir+sign.SignatureFile) }, "not signed"},
		"an older release offered under this version": {func(t *testing.T, s site) {
			old := site{}
			release(t, old, key, "1.0.0")
			s[dir+sign.ChecksumsFile] = old["/v1.0.0/"+sign.ChecksumsFile]
			s[dir+sign.SignatureFile] = old["/v1.0.0/"+sign.SignatureFile]
		}, "another release"},
		"no build for this platform": {func(t *testing.T, s site) {
			sums := []byte(sumLine("ot_"+v+"_windows_amd64.zip", s[dir+"ot_"+v+"_windows_amd64.zip"]))
			sig, _ := sign.Sign(key, sums, sign.ReleaseComment(v))
			s[dir+sign.ChecksumsFile], s[dir+sign.SignatureFile] = sums, sig
		}, "no build for linux/amd64"},
		"a release that does not exist": {func(t *testing.T, s site) { delete(s, dir+sign.ChecksumsFile) }, "no release"},
	}
	for name, c := range cases {
		s := site{}
		release(t, s, key, v)
		c.change(t, s)
		tmp := t.TempDir()
		_, err := updater(s.serve(t), key, "linux").Fetch(context.Background(), v, tmp)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v; want one mentioning %q", name, err, c.want)
		}
		if _, statErr := os.Stat(filepath.Join(tmp, "unpacked")); statErr == nil {
			t.Errorf("%s: something was unpacked", name)
		}
	}

	s := site{}
	release(t, s, key, v)
	if _, err := updater(s.serve(t), key, "linux").Fetch(context.Background(), "../v1.2.0", t.TempDir()); err == nil {
		t.Error("Fetch accepted a version that is a path")
	}
	noKeys := updater(s.serve(t), key, "linux")
	noKeys.Keys = nil
	if _, err := noKeys.Fetch(context.Background(), v, t.TempDir()); err == nil {
		t.Error("Fetch accepted a release with no key to check it against")
	}
	if _, err := updater(s.serve(t), key, "linux").Fetch(context.Background(), v, t.TempDir()); err != nil {
		t.Errorf("the unchanged release was refused: %v", err)
	}
}

func TestFetchReportsUnsigned(t *testing.T) {
	key := newKey(t)
	s := site{}
	release(t, s, key, "1.2.0")
	delete(s, "/v1.2.0/"+sign.SignatureFile)
	_, err := updater(s.serve(t), key, "linux").Fetch(context.Background(), "1.2.0", t.TempDir())
	if !errors.Is(err, ErrUnsigned) {
		t.Errorf("err = %v; want ErrUnsigned", err)
	}
}

func TestLatestRejectsWhatIsNotAVersion(t *testing.T) {
	for _, body := range []string{"", "<!doctype html>", "1.0.0/../../x", "1.0.0 extra", strings.Repeat("1", 40)} {
		s := site{"/latest.txt": []byte(body)}
		if v, err := updater(s.serve(t), newKey(t), "linux").Latest(context.Background()); err == nil {
			t.Errorf("Latest accepted %q as %q", body, v)
		}
	}
}

func TestReplace(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		dir := t.TempDir()
		target, fresh := filepath.Join(dir, "ot.exe"), filepath.Join(dir, "download", "ot.exe")
		os.MkdirAll(filepath.Dir(fresh), 0o755)
		os.WriteFile(target, []byte("old"), 0o755)
		os.WriteFile(fresh, []byte("new"), 0o644)

		if err := Replace(target, fresh, goos); err != nil {
			t.Fatalf("%s: Replace: %v", goos, err)
		}
		if got, _ := os.ReadFile(target); string(got) != "new" {
			t.Errorf("%s: target holds %q", goos, got)
		}
		if _, err := os.Stat(target + ".new"); err == nil {
			t.Errorf("%s: the staged copy was left behind", goos)
		}
		if runtime.GOOS != "windows" {
			if fi, _ := os.Stat(target); fi.Mode().Perm()&0o100 == 0 {
				t.Errorf("%s: target is not executable", goos)
			}
		}
		old, err := os.ReadFile(target + oldSuffix)
		if goos == "windows" {
			if string(old) != "old" {
				t.Errorf("windows: the previous executable should be kept aside until the next run, got %q, %v", old, err)
			}
			Cleanup(target)
			if _, err := os.Stat(target + oldSuffix); err == nil {
				t.Error("windows: Cleanup left the previous executable")
			}
		} else if err == nil {
			t.Errorf("%s: an .old file was left", goos)
		}
	}
}

func TestReplaceLeavesTheTargetWhenTheNewFileIsMissing(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "ot")
	os.WriteFile(target, []byte("old"), 0o755)
	if err := Replace(target, filepath.Join(dir, "missing"), "windows"); err == nil {
		t.Fatal("Replace reported success")
	}
	if got, _ := os.ReadFile(target); string(got) != "old" {
		t.Errorf("target holds %q", got)
	}
}

func TestCheckRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "update-check.json")
	if c := ReadCheck(path); c.Latest != "" || !c.CheckedAt.IsZero() {
		t.Errorf("a missing file read as %+v", c)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := WriteCheck(path, Check{CheckedAt: now, Latest: "1.2.3"}); err != nil {
		t.Fatal(err)
	}
	if c := ReadCheck(path); c.Latest != "1.2.3" || !c.CheckedAt.Equal(now) {
		t.Errorf("read back %+v", c)
	}
	// A file someone edited cannot put text of their choosing in the notice.
	os.WriteFile(path, []byte(`{"latest":"9.9.9 \u001b[31mrun this"}`), 0o644)
	if c := ReadCheck(path); c.Latest != "" {
		t.Errorf("accepted %q", c.Latest)
	}
}

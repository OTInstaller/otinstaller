package cli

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

	"github.com/otinstaller/otinstaller/internal/backend"
	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/selfupdate"
	"github.com/otinstaller/otinstaller/internal/sign"
)

// releaseSite serves signed releases of ot for the machine the test runs on.
type releaseSite struct {
	t     *testing.T
	key   sign.SecretKey
	files map[string][]byte
	srv   *httptest.Server
}

func newReleaseSite(t *testing.T) *releaseSite {
	t.Helper()
	key, err := sign.Generate()
	if err != nil {
		t.Fatal(err)
	}
	s := &releaseSite{t: t, key: key, files: map[string][]byte{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := s.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *releaseSite) updater() *selfupdate.Updater {
	return &selfupdate.Updater{Base: s.srv.URL, HTTP: s.srv.Client(), Keys: []sign.PublicKey{s.key.Public()}, OS: runtime.GOOS, Arch: runtime.GOARCH}
}

// publish adds a release whose executable holds only its own name.
func (s *releaseSite) publish(version string, signed bool) {
	s.t.Helper()
	u := s.updater()
	content := []byte("ot " + version)
	var buf bytes.Buffer
	if runtime.GOOS == "windows" {
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create("ot.exe")
		w.Write(content)
		zw.Close()
	} else {
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{Name: "ot", Mode: 0o755, Size: int64(len(content))})
		tw.Write(content)
		tw.Close()
		gz.Close()
	}
	h := sha256.Sum256(buf.Bytes())
	sums := []byte(hex.EncodeToString(h[:]) + "  " + u.Archive(version) + "\n")
	dir := "/v" + version + "/"
	s.files[dir+u.Archive(version)] = buf.Bytes()
	s.files[dir+sign.ChecksumsFile] = sums
	if signed {
		sig, err := sign.Sign(s.key, sums, sign.ReleaseComment(version))
		if err != nil {
			s.t.Fatal(err)
		}
		s.files[dir+sign.SignatureFile] = sig
	}
	s.files["/latest.txt"] = []byte(version + "\n")
}

// installedOt is an app of the given version whose executable is a file
// the test owns.
func installedOt(t *testing.T, version string) (a *app, exe string, exePath func() (string, error)) {
	t.Helper()
	t.Setenv("OT_HOME", t.TempDir())
	exe = filepath.Join(t.TempDir(), "ot.exe")
	if err := os.WriteFile(exe, []byte("ot "+version), 0o755); err != nil {
		t.Fatal(err)
	}
	a = &app{version: version, env: backend.NewEnv()}
	return a, exe, func() (string, error) { return exe, nil }
}

func holds(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSelfUpdateInstallsTheNewestRelease(t *testing.T) {
	site := newReleaseSite(t)
	site.publish("0.3.0", true)
	site.publish("0.4.0", true)
	a, exe, exePath := installedOt(t, "0.3.0")

	// --check changes nothing.
	if err := a.selfUpdate(context.Background(), site.updater(), "", true, exePath); err != nil {
		t.Fatal(err)
	}
	if got := holds(t, exe); got != "ot 0.3.0" {
		t.Fatalf("--check changed the executable to %q", got)
	}
	if err := a.selfUpdate(context.Background(), site.updater(), "", false, exePath); err != nil {
		t.Fatalf("selfUpdate: %v", err)
	}
	if got := holds(t, exe); got != "ot 0.4.0" {
		t.Errorf("executable holds %q; want ot 0.4.0", got)
	}
	// The look-up is remembered, so the daily one is not made straight after.
	if c := selfupdate.ReadCheck(paths.UpdateCheck()); c.Latest != "0.4.0" || time.Since(c.CheckedAt) > time.Minute {
		t.Errorf("remembered %+v", c)
	}
}

func TestSelfUpdateLeavesOtAlone(t *testing.T) {
	cases := map[string]struct {
		have    string
		publish func(*releaseSite)
		want    string
		wantErr string
	}{
		"already the newest":            {"0.4.0", func(s *releaseSite) { s.publish("0.4.0", true) }, "", ""},
		"newer than the latest release": {"0.5.0", func(s *releaseSite) { s.publish("0.4.0", true) }, "", ""},
		"an unsigned release":           {"0.3.0", func(s *releaseSite) { s.publish("0.4.0", false) }, "", "not signed"},
		"a tampered archive": {"0.3.0", func(s *releaseSite) {
			s.publish("0.4.0", true)
			s.files["/v0.4.0/"+s.updater().Archive("0.4.0")] = []byte("not the archive that was signed")
		}, "", "checksum mismatch"},
		"a build from source":           {devVersion, func(s *releaseSite) { s.publish("0.4.0", true) }, "", "built from source"},
		"a release that does not exist": {"0.3.0", func(s *releaseSite) { s.publish("0.4.0", true) }, "9.9.9", "no release 9.9.9"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			site := newReleaseSite(t)
			c.publish(site)
			a, exe, exePath := installedOt(t, c.have)
			err := a.selfUpdate(context.Background(), site.updater(), c.want, false, exePath)
			switch {
			case c.wantErr == "" && err != nil:
				t.Errorf("err = %v", err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Errorf("err = %v; want one mentioning %q", err, c.wantErr)
			}
			if got := holds(t, exe); got != "ot "+c.have {
				t.Errorf("executable changed to %q", got)
			}
			if leftovers, _ := filepath.Glob(filepath.Join(paths.Cache(), "self-update-*")); len(leftovers) > 0 {
				t.Errorf("left %v behind", leftovers)
			}
		})
	}
}

func TestSelfUpdateToANamedOlderRelease(t *testing.T) {
	site := newReleaseSite(t)
	site.publish("0.3.0", true)
	site.publish("0.4.0", true)
	a, exe, exePath := installedOt(t, "0.4.0")
	if err := a.selfUpdate(context.Background(), site.updater(), "0.3.0", false, exePath); err != nil {
		t.Fatalf("selfUpdate --version 0.3.0: %v", err)
	}
	if got := holds(t, exe); got != "ot 0.3.0" {
		t.Errorf("executable holds %q", got)
	}
}

func TestUpdateNotice(t *testing.T) {
	day := 24 * time.Hour
	latest := func(v string, err error) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return v, err }
	}
	never := func(ctx context.Context) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	asked := func(calls *int, v string) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { *calls++; return v, nil }
	}

	t.Run("a newer release is looked up, remembered and mentioned once a day", func(t *testing.T) {
		a, _, _ := installedOt(t, "0.3.0")
		calls := 0
		a.startUpdateCheck(asked(&calls, "0.4.0"))()
		c := selfupdate.ReadCheck(paths.UpdateCheck())
		if calls != 1 || c.Latest != "0.4.0" || c.NotifiedAt.IsZero() {
			t.Fatalf("calls = %d, remembered %+v", calls, c)
		}
		// Within the day: no second request and no second mention.
		a.startUpdateCheck(asked(&calls, "0.4.0"))()
		if c2 := selfupdate.ReadCheck(paths.UpdateCheck()); calls != 1 || !c2.NotifiedAt.Equal(c.NotifiedAt) {
			t.Errorf("calls = %d, notified again at %v", calls, c2.NotifiedAt)
		}
		// A day later both happen again.
		c.CheckedAt, c.NotifiedAt = c.CheckedAt.Add(-2*day), c.NotifiedAt.Add(-2*day)
		selfupdate.WriteCheck(paths.UpdateCheck(), c)
		a.startUpdateCheck(asked(&calls, "0.4.1"))()
		if c3 := selfupdate.ReadCheck(paths.UpdateCheck()); calls != 2 || c3.Latest != "0.4.1" || time.Since(c3.NotifiedAt) > time.Minute {
			t.Errorf("calls = %d, remembered %+v", calls, c3)
		}
	})

	t.Run("nothing is mentioned when ot is current", func(t *testing.T) {
		a, _, _ := installedOt(t, "0.4.0")
		a.startUpdateCheck(latest("0.4.0", nil))()
		if c := selfupdate.ReadCheck(paths.UpdateCheck()); !c.NotifiedAt.IsZero() || c.CheckedAt.IsZero() {
			t.Errorf("remembered %+v", c)
		}
	})

	t.Run("a failed look-up is not repeated on the next command", func(t *testing.T) {
		a, _, _ := installedOt(t, "0.3.0")
		a.startUpdateCheck(latest("", errors.New("offline")))()
		calls := 0
		a.startUpdateCheck(asked(&calls, "0.4.0"))()
		if calls != 0 {
			t.Error("asked again straight after a failure")
		}
	})

	t.Run("a slow look-up does not hold the command up", func(t *testing.T) {
		a, _, _ := installedOt(t, "0.3.0")
		start := time.Now()
		a.startUpdateCheck(never)()
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("the command waited %s", took)
		}
		// Tried again within the hour or so, not on the very next command.
		calls := 0
		a.startUpdateCheck(asked(&calls, "0.4.0"))()
		if calls != 0 {
			t.Error("asked again straight after a slow look-up")
		}
	})
}

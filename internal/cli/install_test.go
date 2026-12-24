package cli

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/otinstaller/otinstaller/internal/backend"
	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/state"
	"github.com/otinstaller/otinstaller/internal/telemetry"
)

// upstream is a fake GitHub with releases of one tool, "acme".
type upstream struct {
	srv    *httptest.Server
	latest string
}

func newUpstream(t *testing.T, versions ...string) *upstream {
	t.Helper()
	u := &upstream{latest: versions[len(versions)-1]}
	mux := http.NewServeMux()
	for _, v := range versions {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create("acme")
		w.Write([]byte("acme " + v))
		w, _ = zw.Create("acme.exe")
		w.Write([]byte("acme " + v))
		zw.Close()
		archive := buf.Bytes()
		h := sha256.Sum256(archive)
		mux.HandleFunc("/acme/acme/releases/download/v"+v+"/acme.zip", func(w http.ResponseWriter, _ *http.Request) { w.Write(archive) })
		mux.HandleFunc("/acme/acme/releases/download/v"+v+"/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(hex.EncodeToString(h[:]) + "  acme.zip\n"))
		})
	}
	mux.HandleFunc("/repos/acme/acme/releases/latest", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"tag_name":"v` + u.latest + `"}`))
	})
	u.srv = httptest.NewServer(mux)
	t.Cleanup(u.srv.Close)
	return u
}

// otWith returns an app with an empty home whose registry holds "acme",
// pinned at a version, next to the built-in tools.
func otWith(t *testing.T, u *upstream, pinned string) *app {
	t.Helper()
	t.Setenv("OT_HOME", t.TempDir())
	manifest := `name: acme
description: A tool that exists only in tests
homepage: https://example.com/acme
license: MIT
categories: [test]
install:
  - method: github
    repo: acme/acme
    version: "` + pinned + `"
    tag_prefix: v
    bin: acme
    checksums: checksums.txt
    assets:
      ` + runtime.GOOS + "/" + runtime.GOARCH + `: acme.zip
`
	if err := os.MkdirAll(paths.Registry(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.Registry(), "acme.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Load(paths.Registry(), nil)
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Load(paths.State())
	if err != nil {
		t.Fatal(err)
	}
	env := backend.NewEnv()
	env.GitHubURL, env.GitHubAPI = u.srv.URL, u.srv.URL
	env.Stderr = &bytes.Buffer{}
	env.ShimDir = paths.Bin()
	return &app{version: "0.0.0-test", reg: reg, st: st, env: env}
}

func TestInstallUpdateRemove(t *testing.T) {
	u := newUpstream(t, "1.0.0", "1.1.0", "2.0.0")
	a := otWith(t, u, "1.0.0")
	ctx := context.Background()

	inst, err := a.install(ctx, "acme", installOpts{})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if inst.Version != "1.0.0" || holds(t, inst.Bin) != "acme 1.0.0" {
		t.Errorf("installed %s holding %q; want the pinned 1.0.0", inst.Version, holds(t, inst.Bin))
	}
	if inst.Shim == "" || !strings.Contains(holds(t, inst.Shim), "run acme --") {
		t.Errorf("no launcher was written: %q", inst.Shim)
	}
	// The record is in the file, not only in this copy's memory.
	if again, _ := state.Load(paths.State()); again.Get("acme") == nil {
		t.Fatal("the install was not recorded")
	}

	// Installing again changes nothing.
	same, err := a.install(ctx, "acme", installOpts{})
	if err != nil || same != inst {
		t.Errorf("a second install did something: %v", err)
	}

	// The registry's pin is what `ot update` moves to; --latest asks upstream.
	if target, skip, err := a.updateTarget(ctx, inst, false); err != nil || skip != "" || target != "1.0.0" {
		t.Errorf("update target = %q, %q, %v; want the pin", target, skip, err)
	}
	target, _, err := a.updateTarget(ctx, inst, true)
	if err != nil || target != "2.0.0" {
		t.Fatalf("update --latest target = %q, %v; want 2.0.0", target, err)
	}
	newer, err := a.install(ctx, "acme", installOpts{method: inst.Method, version: target})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if holds(t, newer.Bin) != "acme 2.0.0" {
		t.Errorf("after the update the tool holds %q", holds(t, newer.Bin))
	}
	if _, err := os.Stat(inst.Dir); err == nil {
		t.Error("the version that was replaced is still on disk")
	}

	if err := a.remove(ctx, "acme"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(newer.Dir); err == nil {
		t.Error("the tool's files survived remove")
	}
	if _, err := os.Stat(newer.Shim); err == nil {
		t.Error("the launcher survived remove")
	}
	if again, _ := state.Load(paths.State()); again.Get("acme") != nil {
		t.Error("the tool is still recorded as installed")
	}
	if err := a.remove(ctx, "acme"); err == nil {
		t.Error("removing a tool that is not installed reported success")
	}
}

func TestInstallOfAVersionThatDoesNotExistLeavesNothing(t *testing.T) {
	u := newUpstream(t, "1.0.0")
	a := otWith(t, u, "1.0.0")
	if _, err := a.install(context.Background(), "acme", installOpts{version: "9.9.9"}); err == nil {
		t.Fatal("install of a missing version reported success")
	}
	if a.st.Get("acme") != nil {
		t.Error("a failed install was recorded")
	}
	if entries, _ := os.ReadDir(paths.Tools()); len(entries) != 0 {
		t.Errorf("a failed install left %d entries in %s", len(entries), paths.Tools())
	}
}

func TestAnUnknownToolSuggestsTheNearestName(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	_, err := a.install(context.Background(), "sherlok", installOpts{})
	if err == nil || !strings.Contains(err.Error(), "sherlock") {
		t.Errorf("err = %v; want it to suggest sherlock", err)
	}
}

// What `ot mcp` holds in memory must not undo an install made elsewhere.
func TestAnInstallFromAnotherCopyOfOtIsKept(t *testing.T) {
	u := newUpstream(t, "1.0.0")
	server := otWith(t, u, "1.0.0")
	other, err := state.Load(paths.State())
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Put(&state.Installed{Name: "sherlock", Version: "0.16.2", Method: registry.UV}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.install(context.Background(), "acme", installOpts{}); err != nil {
		t.Fatal(err)
	}
	final, _ := state.Load(paths.State())
	if final.Get("sherlock") == nil || final.Get("acme") == nil {
		t.Errorf("the file holds %v; want both tools", final.Names())
	}
}

// A launcher that is empty, as a full disk leaves it, made every run fail
// while `ot install` said the tool was already installed.
func TestADamagedInstallIsInstalledAgain(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	if err := runInstall(t, a, "", "acme"); err != nil {
		t.Fatal(err)
	}
	bin := a.st.Get("acme").Bin
	for name, damage := range map[string]func() error{
		"empty":   func() error { return os.WriteFile(bin, nil, 0o755) },
		"missing": func() error { return os.Remove(bin) },
	} {
		if err := damage(); err != nil {
			t.Fatal(err)
		}
		if err := runInstall(t, a, "", "acme"); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Stat(bin); err != nil || fi.Size() == 0 {
			t.Errorf("%s: the program was not put back (%v)", name, err)
		}
	}
}

func TestUpdatingAToolThatIsNotInstalledIsNotAFault(t *testing.T) {
	a := otWith(t, newUpstream(t, "1.0.0"), "1.0.0")
	cmd := a.updateCmd()
	cmd.SetArgs([]string{"acme"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	if err := cmd.ExecuteContext(context.Background()); telemetry.Kind(err) != "not_installed" {
		t.Errorf("kind %q (%v); want not_installed", telemetry.Kind(err), err)
	}
}

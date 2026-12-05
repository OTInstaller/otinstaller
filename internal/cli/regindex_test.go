package cli

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/sign"
)

// trustNewKey makes a key and has ot trust it for the published index.
func trustNewKey(t *testing.T) sign.SecretKey {
	t.Helper()
	key, err := sign.Generate()
	if err != nil {
		t.Fatal(err)
	}
	old := indexKeys
	indexKeys = func() []sign.PublicKey { return []sign.PublicKey{key.Public()} }
	t.Cleanup(func() { indexKeys = old })
	return key
}

// signedIndex makes an index of the built-in manifests.
func signedIndex(t *testing.T, key sign.SecretKey, serial int64) (data, sig []byte) {
	t.Helper()
	m, err := registry.BuiltinManifests()
	if err != nil {
		t.Fatal(err)
	}
	if data, err = registry.MakeIndex(serial, m); err != nil {
		t.Fatal(err)
	}
	if sig, err = sign.Sign(key, data, registry.IndexComment(serial)); err != nil {
		t.Fatal(err)
	}
	return data, sig
}

func TestIndexFetcher(t *testing.T) {
	var agents []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agents = append(agents, r.UserAgent())
		switch r.URL.Path {
		case "/registry/index.json":
			w.Write([]byte("data"))
		case "/registry/index.json.minisig":
			w.Write([]byte("sig"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("OT_REGISTRY_URL", srv.URL+"/registry/")
	data, sig, err := newIndexFetcher().fetch(context.Background())
	if err != nil || string(data) != "data" || string(sig) != "sig" {
		t.Fatalf("fetch = %q, %q, %v", data, sig, err)
	}
	if len(agents) != 2 || agents[0] != "ot-cli" {
		t.Errorf("user agents %v; want ot-cli, saying nothing about this copy", agents)
	}
	t.Setenv("OT_REGISTRY_URL", srv.URL+"/elsewhere")
	if _, _, err := newIndexFetcher().fetch(context.Background()); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("err = %v; want the 404", err)
	}
}

func TestRegistryUpdateKeepsAVerifiedIndex(t *testing.T) {
	t.Setenv("OT_HOME", t.TempDir())
	a := &app{version: devVersion}
	key := trustNewKey(t)
	data, sig := signedIndex(t, key, 200)
	serve := func(d, s []byte) fetchIndex {
		return func(context.Context) ([]byte, []byte, error) { return d, s, nil }
	}

	if err := a.registryUpdate(context.Background(), serve(data, sig)); err != nil {
		t.Fatal(err)
	}
	if idx := registry.ReadIndex(paths.RegistryIndex(), indexKeys()); idx == nil || idx.Serial != 200 {
		t.Fatalf("kept %v; want the index of serial 200", idx)
	}
	if time.Since(readChecked(paths.RegistryIndex())) > time.Minute {
		t.Error("the time of the look was not recorded")
	}

	// A changed file is refused and the kept copy stays.
	bad := []byte(strings.Replace(string(data), "sherlock", "sherlocK", 1))
	if err := a.registryUpdate(context.Background(), serve(bad, sig)); err == nil {
		t.Error("accepted an index that does not match its signature")
	}
	// An older one is not an error, but is not kept either.
	older, olderSig := signedIndex(t, key, 100)
	if err := a.registryUpdate(context.Background(), serve(older, olderSig)); err != nil {
		t.Errorf("older index: %v", err)
	}
	if idx := registry.ReadIndex(paths.RegistryIndex(), indexKeys()); idx == nil || idx.Serial != 200 {
		t.Errorf("kept %v; want serial 200 still", idx)
	}
	// No network: the error says what failed.
	offline := func(context.Context) ([]byte, []byte, error) { return nil, nil, errors.New("no route to host") }
	if err := a.registryUpdate(context.Background(), offline); err == nil || !strings.Contains(err.Error(), "no route") {
		t.Errorf("err = %v", err)
	}
}

func TestRegistryRefreshAtMostDaily(t *testing.T) {
	t.Setenv("OT_HOME", t.TempDir())
	a := &app{version: "0.4.0"}
	data, sig := signedIndex(t, trustNewKey(t), 200)
	calls := 0
	fetch := func(context.Context) ([]byte, []byte, error) { calls++; return data, sig, nil }

	a.startRegistryRefresh(fetch, time.Second)()
	if calls != 1 {
		t.Fatalf("%d fetches; want 1", calls)
	}
	if idx := registry.ReadIndex(paths.RegistryIndex(), indexKeys()); idx == nil || idx.Serial != 200 {
		t.Errorf("kept %v; want the fetched index", idx)
	}
	a.startRegistryRefresh(fetch, time.Second)()
	if calls != 1 {
		t.Errorf("%d fetches; want none within a day of the last", calls)
	}

	// Too slow: given up on for now, and tried again an hour later.
	writeChecked(paths.RegistryIndex(), time.Now().Add(-48*time.Hour))
	release := make(chan struct{})
	slow := func(context.Context) ([]byte, []byte, error) { <-release; return nil, nil, errors.New("late") }
	a.startRegistryRefresh(slow, 10*time.Millisecond)()
	close(release)
	if next := readChecked(paths.RegistryIndex()).Add(updateCheckEvery); next.Before(time.Now().Add(50*time.Minute)) || next.After(time.Now().Add(70*time.Minute)) {
		t.Errorf("next look at %v; want in about an hour", next)
	}
}

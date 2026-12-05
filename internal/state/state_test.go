package state

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func load(t *testing.T, path string) *State {
	t.Helper()
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPutGetDeleteAcrossLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "state.json")
	s := load(t, path)
	if s.Get("sherlock") != nil || len(s.Names()) != 0 {
		t.Fatal("a missing file is not an empty state")
	}
	if err := s.Put(&Installed{Name: "sherlock", Version: "1.0", Method: "uv"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Ack("sherlock"); err != nil {
		t.Fatal(err)
	}
	again := load(t, path)
	if inst := again.Get("sherlock"); inst == nil || inst.Version != "1.0" || !again.Acked("sherlock") {
		t.Fatalf("read back %+v", inst)
	}
	if err := again.Delete("sherlock"); err != nil {
		t.Fatal(err)
	}
	if third := load(t, path); third.Get("sherlock") != nil || third.Acked("sherlock") {
		t.Error("Delete did not forget the tool and its notice")
	}
	if _, err := os.Stat(path + ".lock"); err == nil {
		t.Error("the lock file was left behind")
	}
}

// Two copies of ot, each with its own view of the file: a change by one
// must not undo a change by the other.
func TestAChangeKeepsWhatAnotherCopyWrote(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	server, terminal := load(t, path), load(t, path) // `ot mcp`, and a terminal

	if err := terminal.Put(&Installed{Name: "maigret", Version: "1"}); err != nil {
		t.Fatal(err)
	}
	// The server has not looked since, and now installs something itself.
	if err := server.Put(&Installed{Name: "holehe", Version: "2"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(load(t, path).Names(), ","); got != "holehe,maigret" {
		t.Errorf("file holds %q; the terminal's install was lost", got)
	}
	// And the server now sees what the terminal installed.
	if server.Get("maigret") == nil {
		t.Error("the server did not pick up the other copy's change")
	}
}

func TestRefreshSeesAnotherCopysChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	server, terminal := load(t, path), load(t, path)
	if err := server.Refresh(); err != nil {
		t.Fatal(err)
	}
	if err := terminal.Put(&Installed{Name: "maigret", Version: "1"}); err != nil {
		t.Fatal(err)
	}
	if server.Get("maigret") != nil {
		t.Fatal("the server saw a change before looking")
	}
	if err := server.Refresh(); err != nil {
		t.Fatal(err)
	}
	if server.Get("maigret") == nil {
		t.Error("Refresh did not read the changed file")
	}
	if err := terminal.Delete("maigret"); err != nil {
		t.Fatal(err)
	}
	if err := server.Refresh(); err != nil || server.Get("maigret") != nil {
		t.Errorf("Refresh did not see the removal (err %v)", err)
	}
}

func TestManyCopiesChangingAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	const copies, each = 8, 6
	var wg sync.WaitGroup
	errs := make(chan error, copies*each)
	for c := 0; c < copies; c++ {
		s := load(t, path)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				if err := s.Put(&Installed{Name: fmt.Sprintf("tool-%d-%d", c, i)}); err != nil {
					errs <- err
				}
				s.Names() // readers alongside writers
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if got := len(load(t, path).Names()); got != copies*each {
		t.Errorf("file holds %d tools; want %d", got, copies*each)
	}
}

func TestALockLeftBehindIsTakenOver(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	lockFile := path + ".lock"
	if err := os.WriteFile(lockFile, []byte("999999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * lockStale)
	if err := os.Chtimes(lockFile, old, old); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := load(t, path).Put(&Installed{Name: "sherlock"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("waited %s on a lock nobody holds", took)
	}
}

func TestACorruptFileIsReportedNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	os.WriteFile(path, []byte("{not json"), 0o644)
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Errorf("Load err = %v", err)
	}
	good := filepath.Join(t.TempDir(), "state.json")
	s := load(t, good)
	os.WriteFile(good, []byte("{not json"), 0o644)
	if err := s.Put(&Installed{Name: "sherlock"}); err == nil {
		t.Error("Put wrote over a file it could not read")
	}
	if data, _ := os.ReadFile(good); string(data) != "{not json" {
		t.Errorf("the unreadable file was changed to %q", data)
	}
}

// Package state records which tools ot has installed.
//
// Several copies of ot can run at once: `ot mcp` stays up for a whole
// conversation while its user installs a tool from a terminal, and two
// terminals can install at the same time. So a change is never written from
// memory alone. Every change takes a lock file, reads the file as it is now,
// applies the one change and writes it back, and what is in memory follows
// the file.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Installed describes one installed tool. A value handed out by State is
// shared and must not be changed; a new install is a new value.
type Installed struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Method  string `json:"method"`
	// Bin is the executable: an absolute path, or for system packages a bare
	// name resolved on PATH at run time.
	Bin string `json:"bin,omitempty"`
	// Dir is the install directory (release archives only).
	Dir string `json:"dir,omitempty"`
	// Package is the uv tool name or the system package name.
	Package string `json:"package,omitempty"`
	// Entry is the script a source install runs with Bin.
	Entry string `json:"entry,omitempty"`
	// Image is the Docker image reference.
	Image string `json:"image,omitempty"`
	// RunArgs are extra `docker run` arguments.
	RunArgs     []string  `json:"run_args,omitempty"`
	Shim        string    `json:"shim,omitempty"`
	InstalledAt time.Time `json:"installed_at"`
}

// file is the persisted form.
type file struct {
	Tools map[string]*Installed `json:"tools"`
	// Acked lists active-scan tools whose authorisation notice was shown.
	Acked map[string]bool `json:"acked,omitempty"`
}

// State is the record of installed tools. It is safe for use by several
// goroutines.
type State struct {
	path string

	mu   sync.RWMutex
	data file
	// seen is the file as it was when last read, to notice another copy of
	// ot changing it.
	seen stamp
}

// stamp identifies a version of the file cheaply.
type stamp struct {
	mod  time.Time
	size int64
}

func stampOf(path string) stamp {
	fi, err := os.Stat(path)
	if err != nil {
		return stamp{}
	}
	return stamp{fi.ModTime(), fi.Size()}
}

// Load reads the state file; a missing file is an empty state.
func Load(path string) (*State, error) {
	s := &State{path: path}
	if err := s.read(); err != nil {
		return nil, err
	}
	return s, nil
}

// read replaces what is in memory with what is in the file. The caller
// holds no lock on mu.
func (s *State) read() error {
	seen := stampOf(s.path)
	var f file
	data, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(data, &f); err != nil {
			return errors.New("state file " + s.path + " is corrupt: " + err.Error())
		}
	}
	if f.Tools == nil {
		f.Tools = map[string]*Installed{}
	}
	if f.Acked == nil {
		f.Acked = map[string]bool{}
	}
	s.mu.Lock()
	s.data, s.seen = f, seen
	s.mu.Unlock()
	return nil
}

// Refresh reads the file again if another copy of ot has changed it. A
// long-running ot calls it before answering from the state.
func (s *State) Refresh() error {
	s.mu.RLock()
	same := s.seen == stampOf(s.path)
	s.mu.RUnlock()
	if same {
		return nil
	}
	return s.read()
}

// Get returns an installed tool, or nil.
func (s *State) Get(name string) *Installed {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Tools[name]
}

// Names returns the installed tool names, sorted.
func (s *State) Names() []string {
	s.mu.RLock()
	names := make([]string, 0, len(s.data.Tools))
	for n := range s.data.Tools {
		names = append(names, n)
	}
	s.mu.RUnlock()
	sort.Strings(names)
	return names
}

// Acked reports whether a tool's authorisation notice has been shown.
func (s *State) Acked(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Acked[name]
}

// Put records an install.
func (s *State) Put(inst *Installed) error {
	return s.change(func(f *file) { f.Tools[inst.Name] = inst })
}

// Delete forgets a tool, and that its notice was shown.
func (s *State) Delete(name string) error {
	return s.change(func(f *file) {
		delete(f.Tools, name)
		delete(f.Acked, name)
	})
}

// Ack records that a tool's authorisation notice was shown.
func (s *State) Ack(name string) error {
	return s.change(func(f *file) { f.Acked[name] = true })
}

// change applies one change to the file as it is now, under the lock file,
// so that a change made by another copy of ot in the meantime is kept.
func (s *State) change(apply func(*file)) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	unlock, err := lock(s.path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.read(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	apply(&s.data)
	data, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", s.path, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		os.Remove(tmp)
		return err
	}
	s.seen = stampOf(s.path)
	return nil
}

// How long a change waits for another copy of ot to finish its own, and
// how old a lock file must be to count as left behind by a copy that died.
// A change holds the lock for a few milliseconds.
const (
	lockWait  = 10 * time.Second
	lockStale = 30 * time.Second
)

// lock takes the lock file and returns the function that releases it.
func lock(path string) (unlock func(), err error) {
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			fmt.Fprintf(f, "%d\n", os.Getpid())
			f.Close()
			return func() { os.Remove(path) }, nil
		}
		// On Windows a lock file that is being deleted answers "access denied" for a moment.
		if !errors.Is(err, fs.ErrExist) && !errors.Is(err, fs.ErrPermission) {
			return nil, err
		}
		fi, statErr := os.Stat(path)
		if errors.Is(statErr, fs.ErrNotExist) && errors.Is(err, fs.ErrPermission) {
			return nil, err // the directory cannot be written, which waiting will not change
		}
		if statErr == nil && time.Since(fi.ModTime()) > lockStale {
			os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("another copy of ot is changing the record of installed tools; if none is running, delete %s", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

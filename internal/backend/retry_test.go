package backend

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// flaky serves a release whose archive fails `failures` times before it
// succeeds. fail writes one failed answer.
func flaky(t *testing.T, archive []byte, failures int32, fail func(http.ResponseWriter)) (*Env, *atomic.Int32) {
	t.Helper()
	t.Setenv("OT_HOME", t.TempDir())
	var asked atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/acme/tool/releases/download/v1.2.3/tool_1.2.3_linux_amd64.zip", func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1) <= failures {
			fail(w)
			return
		}
		w.Write(archive)
	})
	mux.HandleFunc("/acme/tool/releases/download/v1.2.3/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(sum(archive) + "  tool_1.2.3_linux_amd64.zip\n"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	env := NewEnv()
	env.OS, env.Arch = "linux", "amd64"
	env.GitHubURL, env.GitHubAPI = srv.URL, srv.URL
	env.Stderr = &bytes.Buffer{}
	env.RetryWait = time.Millisecond
	return env, &asked
}

func overloaded(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }

// cutOff promises more than it sends, then drops the connection.
func cutOff(w http.ResponseWriter) {
	w.Header().Set("Content-Length", "100000")
	w.Write([]byte("PK only the start of the archive"))
	panic(http.ErrAbortHandler)
}

func TestDownloadIsTriedAgain(t *testing.T) {
	archive := zipOf(t, map[string]string{"tool": "#!/bin/sh\n"})
	for name, fail := range map[string]func(http.ResponseWriter){"after a busy server": overloaded, "after a download that broke off": cutOff} {
		env, asked := flaky(t, archive, 2, fail)
		inst, err := (&github{env}).Install(context.Background(), tool, method, "1.2.3")
		if err != nil {
			t.Fatalf("%s: Install: %v", name, err)
		}
		if asked.Load() != 3 {
			t.Errorf("%s: the archive was asked for %d times; want 3", name, asked.Load())
		}
		if _, err := os.Stat(inst.Bin); err != nil {
			t.Errorf("%s: nothing was installed: %v", name, err)
		}
	}
}

func TestDownloadGivesUp(t *testing.T) {
	archive := zipOf(t, map[string]string{"tool": "#!/bin/sh\n"})

	env, asked := flaky(t, archive, 99, overloaded)
	_, err := (&github{env}).Install(context.Background(), tool, method, "1.2.3")
	if err == nil || !strings.Contains(err.Error(), "503") || asked.Load() != attempts {
		t.Errorf("a server that stays busy: err = %v after %d tries; want a 503 after %d", err, asked.Load(), attempts)
	}

	// What will be the same next time is not tried again.
	for name, code := range map[string]int{"a missing file": http.StatusNotFound, "a rate limit": http.StatusForbidden} {
		env, asked := flaky(t, archive, 99, func(w http.ResponseWriter) { w.WriteHeader(code) })
		if _, err := (&github{env}).Install(context.Background(), tool, method, "1.2.3"); err == nil || asked.Load() != 1 {
			t.Errorf("%s: err = %v after %d tries; want an error after 1", name, err, asked.Load())
		}
	}

	// Nor is a download the user interrupted.
	env, asked = flaky(t, archive, 99, overloaded)
	env.RetryWait = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	if _, err := (&github{env}).Install(ctx, tool, method, "1.2.3"); err == nil || time.Since(start) > 10*time.Second {
		t.Errorf("an interrupted download: err = %v after %s", err, time.Since(start))
	}
}

func TestRateLimitIsExplained(t *testing.T) {
	archive := zipOf(t, map[string]string{"tool": "x"})
	env, _ := flaky(t, archive, 99, func(w http.ResponseWriter) { w.WriteHeader(http.StatusForbidden) })
	_, err := (&github{env}).Install(context.Background(), tool, method, "1.2.3")
	if err == nil || !strings.Contains(err.Error(), "GITHUB_TOKEN") {
		t.Errorf("err = %v; want it to mention GITHUB_TOKEN", err)
	}
}

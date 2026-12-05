package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"OT_TELEMETRY", "DO_NOT_TRACK", "OT_TELEMETRY_URL"} {
		t.Setenv(k, "")
	}
}

func TestStatus(t *testing.T) {
	clearEnv(t)
	path := filepath.Join(t.TempDir(), "telemetry.json")

	if on, _ := Status(path, "1.2.3"); !on {
		t.Fatal("a released version with no settings should report")
	}
	if on, why := Status(path, "dev"); on || !strings.Contains(why, "development") {
		t.Fatalf("a development build should not report, got %v %q", on, why)
	}

	t.Setenv("OT_TELEMETRY", "off")
	if on, why := Status(path, "1.2.3"); on || !strings.Contains(why, "OT_TELEMETRY") {
		t.Fatalf("OT_TELEMETRY=off should win, got %v %q", on, why)
	}
	t.Setenv("OT_TELEMETRY", "")

	t.Setenv("DO_NOT_TRACK", "1")
	if on, _ := Status(path, "1.2.3"); on {
		t.Fatal("DO_NOT_TRACK=1 should turn reports off")
	}
	t.Setenv("DO_NOT_TRACK", "")

	if err := SetEnabled(path, false); err != nil {
		t.Fatal(err)
	}
	if on, why := Status(path, "1.2.3"); on || !strings.Contains(why, "ot telemetry off") {
		t.Fatalf("the settings file should turn reports off, got %v %q", on, why)
	}
	if New(path, "1.2.3") != nil {
		t.Fatal("New should return nil when reports are off")
	}
	if err := SetEnabled(path, true); err != nil {
		t.Fatal(err)
	}
	if on, _ := Status(path, "1.2.3"); !on {
		t.Fatal("turning reports back on should work")
	}
}

func TestFirstNoticeIsGivenOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "telemetry.json")
	if !FirstNotice(path) {
		t.Fatal("the first call should owe the notice")
	}
	if FirstNotice(path) {
		t.Fatal("the second call should not")
	}
	// The notice must not undo a choice already made.
	SetEnabled(path, false)
	FirstNotice(path)
	if s := readSettings(path); s.Enabled == nil || *s.Enabled {
		t.Fatal("FirstNotice changed the enabled setting")
	}
}

func TestSendPostsOnlyTheReport(t *testing.T) {
	clearEnv(t)
	got := make(chan map[string]any, 4)
	// The two reports can arrive at the same moment, so each request hands its own value over.
	agents := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agents <- r.Header.Get("User-Agent")
		body, _ := io.ReadAll(r.Body)
		var m map[string]any
		json.Unmarshal(body, &m)
		got <- m
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	t.Setenv("OT_TELEMETRY_URL", srv.URL)

	c := New(filepath.Join(t.TempDir(), "telemetry.json"), "1.2.3")
	if c == nil {
		t.Fatal("expected a client")
	}
	c.SetClient("claude-code", "2.1.0", "2025-06-18")
	started := time.Now()
	c.Send(Report{Event: "tool_call", Tool: "scan", ScanKind: "username", DurationMS: 42}, started)
	c.Send(Report{Event: "tool_call", Tool: "run_tool", OSINTTool: "sherlock", IsError: true, ErrorType: "timeout"}, started)
	c.Close()

	first, second := <-got, <-got
	if first["tool"] != "scan" {
		first, second = second, first
	}
	for i := 0; i < 2; i++ {
		if agent := <-agents; agent != "ot/1.2.3" {
			t.Errorf("User-Agent = %q", agent)
		}
	}
	session, _ := first["session"].(string)
	if !regexp.MustCompile(`^ses_[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(session) {
		t.Errorf("session %q is not ses_<UUIDv7>", session)
	}
	if second["session"] != session {
		t.Error("two calls in one conversation should share a session")
	}
	if first["client_name"] != "claude-code" || first["protocol"] != "2025-06-18" || first["ot_version"] != "1.2.3" || first["v"] != float64(1) {
		t.Errorf("shared fields are wrong: %v", first)
	}
	if second["error_type"] != "timeout" || second["is_error"] != true || second["osint_tool"] != "sherlock" {
		t.Errorf("failure fields are wrong: %v", second)
	}
	// Nothing but the documented fields may leave the machine.
	allowed := map[string]bool{"v": true, "event": true, "session": true, "ts": true, "ot_version": true, "os": true, "arch": true,
		"client_name": true, "client_version": true, "protocol": true, "tool": true, "duration_ms": true, "is_error": true,
		"error_type": true, "scan_kind": true, "osint_tool": true}
	for _, m := range []map[string]any{first, second} {
		for k := range m {
			if !allowed[k] {
				t.Errorf("unexpected field %q in a report", k)
			}
		}
	}
}

func TestNewConversationAfterAHandshakeOrALongPause(t *testing.T) {
	clearEnv(t)
	sessions := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct{ Session string }
		json.NewDecoder(r.Body).Decode(&m)
		sessions <- m.Session
	}))
	defer srv.Close()
	t.Setenv("OT_TELEMETRY_URL", srv.URL)
	c := New(filepath.Join(t.TempDir(), "telemetry.json"), "1.2.3")

	c.Send(Report{Event: "tools_list"}, time.Now())
	c.Close()
	a := <-sessions

	c.mu.Lock()
	c.lastUsed = time.Now().Add(-sessionIdle - time.Second)
	c.mu.Unlock()
	c.Send(Report{Event: "tools_list"}, time.Now())
	c.Close()
	b := <-sessions

	c.SetClient("x", "1", "2025-06-18")
	c.Send(Report{Event: "initialize"}, time.Now())
	c.Close()
	d := <-sessions

	if a == b || b == d || a == d {
		t.Errorf("expected three different sessions, got %q %q %q", a, b, d)
	}
}

func TestNilClientDoesNothing(t *testing.T) {
	var c *Client
	c.SetClient("a", "b", "c")
	c.Send(Report{Event: "tool_call"}, time.Now())
	c.Close()
}

func TestAFailingServerNeverBlocks(t *testing.T) {
	clearEnv(t)
	t.Setenv("OT_TELEMETRY_URL", "http://127.0.0.1:1/unreachable")
	c := New(filepath.Join(t.TempDir(), "telemetry.json"), "1.2.3")
	start := time.Now()
	c.Send(Report{Event: "tool_call", Tool: "scan"}, start)
	if time.Since(start) > 200*time.Millisecond {
		t.Error("Send waited for the network")
	}
	c.Close()
	if time.Since(start) > 5*time.Second {
		t.Error("Close waited too long")
	}
}

func TestErrorType(t *testing.T) {
	var syntaxErr error
	syntaxErr = json.Unmarshal([]byte("{"), &struct{}{})
	cases := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{context.DeadlineExceeded, "timeout"},
		{fmt.Errorf("running: %w", context.Canceled), "cancelled"},
		{errors.New("nmap sends traffic to its target, and this server was started without --allow-active"), "permission"},
		{errors.New("sherlock is not installed; the user can install it with `ot install sherlock`"), "not_installed"},
		{errors.New("none of the tools for a username scan are installed (sherlock, maigret, socialscan)"), "not_installed"},
		{errors.New(`unknown target kind "ip" (use username, email, domain, phone)`), "validation"},
		{syntaxErr, "validation"},
		{errors.New("something else"), "Error"},
	}
	for _, c := range cases {
		if got := ErrorType(c.err); got != c.want {
			t.Errorf("ErrorType(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

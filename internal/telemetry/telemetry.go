// Package telemetry reports how ot is used, so that its maintainers can see
// what to fix: which commands ran and whether they worked, which tools were
// installed and how, how each tool did in a scan, and which of ot's MCP
// tools an agent called. This file holds what `ot mcp` reports and the
// settings; usage.go holds what the other commands report.
//
// A report never holds a target, an argument, a file name, any output or an
// error message. It is sent to ot's own site, not to an analytics service.
//
// A report carries two random ids: one that lasts for one run of ot, or one
// conversation with an agent, and one for this copy of ot, which is kept in
// the settings file and tells one install from another: how many there are,
// and whether they are still in use a month later. It is made from random
// bytes alone, nothing of the machine or the person goes into it, and
// `ot telemetry off` deletes it.
//
// Reports are on by default and can be turned off with `ot telemetry off`,
// OT_TELEMETRY=off or DO_NOT_TRACK=1. Nothing is reported from a run that
// was asked to use a proxy or Tor. https://otinstaller.com/privacy/ says
// the same in full.
package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// DefaultURL is where reports go. OT_TELEMETRY_URL overrides it.
const DefaultURL = "https://otinstaller.com/v1/telemetry"

// sessionIdle is how long a server may sit unused before the next call counts
// as a new conversation: one `ot mcp` process can serve many chats.
const sessionIdle = 30 * time.Minute

// Report is one message to the site. The fields here are all there is.
type Report struct {
	V             int    `json:"v"`
	Event         string `json:"event"` // "initialize", "tools_list" or "tool_call"
	Session       string `json:"session"`
	Install       string `json:"install,omitempty"`
	TS            string `json:"ts"`
	OTVersion     string `json:"ot_version,omitempty"`
	OS            string `json:"os"`
	Arch          string `json:"arch"`
	ClientName    string `json:"client_name,omitempty"`
	ClientVersion string `json:"client_version,omitempty"`
	Protocol      string `json:"protocol,omitempty"`
	Tool          string `json:"tool,omitempty"`
	DurationMS    int64  `json:"duration_ms,omitempty"`
	IsError       bool   `json:"is_error,omitempty"`
	ErrorType     string `json:"error_type,omitempty"`
	ScanKind      string `json:"scan_kind,omitempty"`
	OSINTTool     string `json:"osint_tool,omitempty"`
}

// settings is the file ot keeps under its home directory.
type settings struct {
	// Enabled is nil until the user chooses.
	Enabled *bool `json:"enabled,omitempty"`
	// Noticed records that the notice about reporting was shown once. It is
	// what copies of ot up to 0.5.0 read; Notice says which notice it was.
	Noticed bool `json:"noticed,omitempty"`
	Notice  int  `json:"notice,omitempty"`
	// FirstRun is true until the first report from this home has been made.
	FirstRun bool `json:"first_run,omitempty"`
	// Install is the random id of this copy of ot, "ins_" and a UUID. It is
	// made when the first report is, and deleted when reports are turned off.
	Install string `json:"install,omitempty"`
	// RetryAfter is set when the site could not be reached: no report is
	// tried again before it.
	RetryAfter time.Time `json:"retry_after,omitzero"`
}

func readSettings(path string) settings {
	var s settings
	data, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	json.Unmarshal(data, &s)
	return s
}

func writeSettings(path string, s settings) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// SetEnabled records the user's choice in the settings file. Turning
// reports off also deletes the id of this copy of ot, so turning them on
// again starts under a new one.
func SetEnabled(path string, on bool) error {
	s := readSettings(path)
	s.Enabled = &on
	if !on {
		s.Install = ""
	}
	return writeSettings(path, s)
}

// Install returns the id reports from this copy of ot carry, or "" when
// none has been made yet.
func Install(path string) string { return readSettings(path).Install }

// installForm is what an id of ours looks like. One that does not fit, in a
// settings file someone edited, is replaced.
func installForm(id string) bool {
	return len(id) == 40 && strings.HasPrefix(id, "ins_") && strings.Trim(id[4:], "0123456789abcdef-") == ""
}

// reporting reads the settings for a report that is about to be made. It
// says no when reports were turned off since this run started, and otherwise
// returns the settings with the id of this copy of ot in them, made now if
// there was none.
func reporting(path string) (settings, bool) {
	s := readSettings(path)
	if s.Enabled != nil && !*s.Enabled {
		return s, false
	}
	if !installForm(s.Install) {
		s.Install = "ins_" + uuidv4()
		writeSettings(path, s)
	}
	return s, true
}

// Status says whether reports are sent and, if not, why. The environment
// wins over the settings file, so a variable set for one run is enough.
func Status(path, version string) (on bool, reason string) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("OT_TELEMETRY"))) {
	case "0", "off", "false", "no":
		return false, "OT_TELEMETRY is set to off"
	}
	if v := strings.TrimSpace(os.Getenv("DO_NOT_TRACK")); v != "" && v != "0" {
		return false, "DO_NOT_TRACK is set"
	}
	if s := readSettings(path); s.Enabled != nil && !*s.Enabled {
		return false, "turned off with `ot telemetry off`"
	}
	// A build without a version is someone working on ot, not using it.
	if (version == "" || version == "dev") && os.Getenv("OT_TELEMETRY_URL") == "" {
		return false, "this is a development build"
	}
	return true, ""
}

// URL is where reports are sent.
func URL() string {
	if v := os.Getenv("OT_TELEMETRY_URL"); v != "" {
		return v
	}
	return DefaultURL
}

// Client sends reports in the background. A nil Client sends nothing, so
// callers need not check whether reporting is on.
type Client struct {
	settings string
	url      string
	version  string
	http     *http.Client

	mu       sync.Mutex
	session  string
	lastUsed time.Time
	client   [3]string // name, version and protocol from the handshake
	wg       sync.WaitGroup
}

// New returns a client, or nil when reports are off.
func New(settingsPath, version string) *Client {
	if on, _ := Status(settingsPath, version); !on {
		return nil
	}
	return &Client{settings: settingsPath, url: URL(), version: version, http: &http.Client{Timeout: 4 * time.Second}}
}

// SetClient remembers what the agent said about itself in the handshake, and
// starts a new conversation.
func (c *Client) SetClient(name, version, protocol string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.client = [3]string{clip(name, 80), clip(version, 40), clip(protocol, 20)}
	c.session = ""
	c.mu.Unlock()
}

// Send fills in the fields every report shares and posts it without waiting.
// A report that cannot be delivered is dropped: reporting must never slow a
// tool call down or make one fail.
func (c *Client) Send(r Report, started time.Time) {
	if c == nil {
		return
	}
	// The server runs for hours: reports may have been turned off since.
	s, on := reporting(c.settings)
	if !on {
		return
	}
	r.Install = s.Install
	c.mu.Lock()
	if c.session == "" || time.Since(c.lastUsed) >= sessionIdle {
		c.session = "ses_" + uuidv7(started)
	}
	c.lastUsed = time.Now()
	r.V, r.Session = 1, c.session
	r.ClientName, r.ClientVersion, r.Protocol = c.client[0], c.client[1], c.client[2]
	c.mu.Unlock()

	r.TS = started.UTC().Format(time.RFC3339Nano)
	r.OTVersion, r.OS, r.Arch = c.version, runtime.GOOS, runtime.GOARCH

	body, err := json.Marshal(r)
	if err != nil {
		return
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		req, err := http.NewRequest(http.MethodPost, c.url, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "ot/"+c.version)
		if resp, err := c.http.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
}

// Close waits a short while for reports still on their way.
func (c *Client) Close() {
	if c == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

// ErrorType puts a failed call into one of a few groups. The message itself
// stays on this machine: it can name a target.
func ErrorType(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	var syntax *json.SyntaxError
	var badType *json.UnmarshalTypeError
	switch {
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(msg, "timed out"):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case strings.Contains(msg, "--allow-active"):
		return "permission"
	case strings.Contains(msg, "not installed"), strings.Contains(msg, "none of the tools"):
		return "not_installed"
	case errors.As(err, &syntax), errors.As(err, &badType),
		strings.Contains(msg, "unknown target kind"), strings.Contains(msg, "unknown tool"), strings.Contains(msg, "no such tool"):
		return "validation"
	case errors.Is(err, fs.ErrPermission):
		return "permission"
	}
	return "Error"
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// uuidv7 is a UUID whose first 48 bits are the time in milliseconds and whose
// remaining bits are random (RFC 9562), so ids sort by when they were made.
func uuidv7(t time.Time) string {
	var b [16]byte
	rand.Read(b[:])
	ms := uint64(t.UnixMilli())
	b[0], b[1], b[2], b[3], b[4], b[5] = byte(ms>>40), byte(ms>>32), byte(ms>>24), byte(ms>>16), byte(ms>>8), byte(ms)
	b[6] = b[6]&0x0f | 0x70
	b[8] = b[8]&0x3f | 0x80
	return uuidText(b)
}

// uuidv4 is a UUID made of random bits alone, so it says nothing, not even
// when it was made.
func uuidv4() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return uuidText(b)
}

func uuidText(b [16]byte) string {
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

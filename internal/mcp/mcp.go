// Package mcp is a small Model Context Protocol server: JSON-RPC 2.0 over
// stdio, one message per line, exposing a fixed set of tools. It implements
// only what a tools-only server needs.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// Tool is one callable the server offers.
type Tool struct {
	Name string
	// Title is a short name for people to read.
	Title       string
	Description string
	// InputSchema is the JSON Schema of the arguments object.
	InputSchema map[string]any

	// The next three tell a client how careful to be with the tool. They
	// are hints: a client may ask its user before a call, or not, by them.
	//
	// ReadOnly: the tool changes nothing on the user's machine.
	ReadOnly bool
	// Additive: the tool adds to what is there and never overwrites or
	// removes. It matters only for a tool that is not ReadOnly.
	Additive bool
	// Local: the tool reaches nothing outside the user's machine.
	Local bool

	// Structured says the text Handler returns is a JSON object. Clients
	// that take structured results get it as one, beside the text.
	Structured bool

	// Handler returns the text shown to the model. A returned error is
	// reported as a failed call, not a protocol error, so the model can
	// read it and adjust.
	Handler func(ctx context.Context, args json.RawMessage) (string, error)
}

// Server serves tools to one client.
type Server struct {
	Name    string
	Version string
	Tools   []Tool
	// Instructions tell the model how the tools fit together.
	Instructions string
	// Observe, if set, is told about each handshake, tool listing and
	// finished tool call. It runs on the request's own goroutine and must
	// not block.
	Observe func(Event)
}

// Event is what an Observer learns about one request.
type Event struct {
	// Kind is the request's method: "initialize", "tools/list" or "tools/call".
	Kind    string
	Started time.Time

	// From the handshake.
	ClientName, ClientVersion, Protocol string

	// From a tool call.
	Tool     string
	Args     json.RawMessage
	Duration time.Duration
	Err      error
}

func (s *Server) observe(e Event) {
	if s.Observe != nil {
		s.Observe(e)
	}
}

// versions are the protocol revisions this server speaks, newest first.
var versions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// The revisions that added what the server sends only to clients that know
// it. A revision is a date, so they compare as text.
const (
	withAnnotations = "2025-03-26" // tool annotations, a message on progress
	withStructured  = "2025-06-18" // structured results, tool titles
)

// describe is a tool's entry in tools/list for a client speaking version.
func (t *Tool) describe(version string) map[string]any {
	d := map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.InputSchema}
	if version >= withAnnotations {
		hints := map[string]any{"readOnlyHint": t.ReadOnly, "openWorldHint": !t.Local}
		if !t.ReadOnly {
			hints["destructiveHint"] = !t.Additive
		}
		if t.Title != "" {
			hints["title"] = t.Title
		}
		d["annotations"] = hints
	}
	if version >= withStructured && t.Title != "" {
		d["title"] = t.Title
	}
	return d
}

type progressKey struct{}

// Progress tells the client how far a tool call has got: done of total
// steps, and a line about the latest. It does nothing unless the client
// asked for progress on this call. done must grow from one call to the next.
func Progress(ctx context.Context, done, total int, message string) {
	if report, ok := ctx.Value(progressKey{}).(func(int, int, string)); ok {
		report(done, total, message)
	}
}

type notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Serve reads requests from in and writes responses to out until in ends
// or ctx is cancelled. Tool calls run concurrently, so a long scan does
// not block other requests.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, cancelAll := context.WithCancel(ctx)
	defer cancelAll()

	var (
		writeMu sync.Mutex
		wg      sync.WaitGroup
		mu      sync.Mutex
		running = map[string]context.CancelFunc{}
	)
	write := func(msg any) {
		data, err := json.Marshal(msg)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		out.Write(append(data, '\n'))
	}
	se := &conn{
		send:    func(resp response) { resp.JSONRPC = "2.0"; write(resp) },
		notify:  func(method string, params any) { write(notification{"2.0", method, params}) },
		wg:      &wg,
		mu:      &mu,
		running: running,
	}
	send := se.send
	defer wg.Wait()

	r := bufio.NewReaderSize(in, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			var req request
			if jerr := json.Unmarshal(line, &req); jerr != nil {
				send(response{ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error: " + jerr.Error()}})
			} else {
				s.dispatch(ctx, req, se)
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}

// conn is one client's connection.
type conn struct {
	send   func(response)
	notify func(method string, params any)
	// version is the protocol revision agreed in the handshake, "" before
	// it. Only the goroutine that reads requests touches it.
	version string

	wg      *sync.WaitGroup
	mu      *sync.Mutex
	running map[string]context.CancelFunc
}

func (s *Server) dispatch(ctx context.Context, req request, se *conn) {
	send, wg, mu, running := se.send, se.wg, se.mu, se.running
	isNotification := len(req.ID) == 0
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
			ClientInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		}
		json.Unmarshal(req.Params, &p)
		version := versions[0]
		for _, v := range versions {
			if v == p.ProtocolVersion {
				version = v
			}
		}
		se.version = version
		s.observe(Event{Kind: "initialize", Started: time.Now(), ClientName: p.ClientInfo.Name, ClientVersion: p.ClientInfo.Version, Protocol: version})
		result := map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": s.Name, "version": s.Version},
		}
		if s.Instructions != "" {
			result["instructions"] = s.Instructions
		}
		send(response{ID: req.ID, Result: result})

	case "ping":
		send(response{ID: req.ID, Result: map[string]any{}})

	case "tools/list":
		list := make([]map[string]any, len(s.Tools))
		for i := range s.Tools {
			list[i] = s.Tools[i].describe(se.version)
		}
		send(response{ID: req.ID, Result: map[string]any{"tools": list}})
		s.observe(Event{Kind: "tools/list", Started: time.Now()})

	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Meta      struct {
				// ProgressToken is a string or a number, sent back as it came.
				ProgressToken json.RawMessage `json:"progressToken"`
			} `json:"_meta"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			send(response{ID: req.ID, Error: &rpcError{-32602, "invalid params: " + err.Error()}})
			return
		}
		var tool *Tool
		for i := range s.Tools {
			if s.Tools[i].Name == p.Name {
				tool = &s.Tools[i]
			}
		}
		if tool == nil {
			send(response{ID: req.ID, Error: &rpcError{-32602, fmt.Sprintf("unknown tool %q", p.Name)}})
			return
		}
		if len(p.Arguments) == 0 {
			p.Arguments = json.RawMessage("{}")
		}
		cctx, cancel := context.WithCancel(ctx)
		version := se.version
		if token := p.Meta.ProgressToken; len(token) > 0 && string(token) != "null" {
			cctx = context.WithValue(cctx, progressKey{}, func(done, total int, message string) {
				params := map[string]any{"progressToken": token, "progress": done}
				if total > 0 {
					params["total"] = total
				}
				if message != "" && version >= withAnnotations {
					params["message"] = message
				}
				se.notify("notifications/progress", params)
			})
		}
		id := string(req.ID)
		mu.Lock()
		running[id] = cancel
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				mu.Lock()
				delete(running, id)
				mu.Unlock()
				cancel()
			}()
			started := time.Now()
			text, err := tool.Handler(cctx, p.Arguments)
			result := map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
			switch {
			case err != nil:
				result["content"] = []map[string]any{{"type": "text", "text": err.Error()}}
				result["isError"] = true
			case tool.Structured && version >= withStructured:
				// Only an object counts as a structured result.
				var obj map[string]any
				if json.Unmarshal([]byte(text), &obj) == nil && obj != nil {
					result["structuredContent"] = json.RawMessage(text)
				}
			}
			send(response{ID: req.ID, Result: result})
			s.observe(Event{Kind: "tools/call", Started: started, Tool: tool.Name, Args: p.Arguments, Duration: time.Since(started), Err: err})
		}()

	case "notifications/cancelled":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		json.Unmarshal(req.Params, &p)
		mu.Lock()
		if cancel, ok := running[string(p.RequestID)]; ok {
			cancel()
		}
		mu.Unlock()

	default:
		// Other notifications (such as notifications/initialized) need no
		// reply; an unknown request does.
		if !isNotification {
			send(response{ID: req.ID, Error: &rpcError{-32601, "method not found: " + req.Method}})
		}
	}
}

package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// session runs a server over in-memory pipes.
type session struct {
	t    *testing.T
	in   *io.PipeWriter
	out  *bufio.Reader
	done chan error
}

func start(t *testing.T, s *Server) *session {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	se := &session{t: t, in: inW, out: bufio.NewReader(outR), done: make(chan error, 1)}
	go func() {
		se.done <- s.Serve(context.Background(), inR, outW)
		outW.Close()
	}()
	return se
}

func (s *session) send(msg string) {
	s.t.Helper()
	if _, err := io.WriteString(s.in, msg+"\n"); err != nil {
		s.t.Fatal(err)
	}
}

func (s *session) recv() map[string]any {
	s.t.Helper()
	type res struct {
		line string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		l, err := s.out.ReadString('\n')
		ch <- res{l, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			s.t.Fatalf("reading response: %v", r.err)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(r.line), &m); err != nil {
			s.t.Fatalf("response is not JSON: %q", r.line)
		}
		return m
	case <-time.After(5 * time.Second):
		s.t.Fatal("no response within 5s")
		return nil
	}
}

func server() *Server {
	return &Server{
		Name: "ot", Version: "test",
		Tools: []Tool{
			{Name: "echo", Description: "Echo", InputSchema: map[string]any{"type": "object"},
				Handler: func(_ context.Context, args json.RawMessage) (string, error) { return "got " + string(args), nil }},
			{Name: "fail", Description: "Fail", InputSchema: map[string]any{"type": "object"},
				Handler: func(context.Context, json.RawMessage) (string, error) { return "", errors.New("target is not valid") }},
			{Name: "wait", Description: "Wait", InputSchema: map[string]any{"type": "object"},
				Handler: func(ctx context.Context, _ json.RawMessage) (string, error) {
					<-ctx.Done()
					return "", errors.New("cancelled")
				}},
		},
	}
}

func text(resp map[string]any) (string, bool) {
	result := resp["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)
	isErr, _ := result["isError"].(bool)
	return content["text"].(string), isErr
}

func TestHandshakeAndToolCalls(t *testing.T) {
	s := start(t, server())

	s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{}}}`)
	init := s.recv()["result"].(map[string]any)
	if init["protocolVersion"] != "2025-03-26" {
		t.Errorf("protocolVersion = %v; want the client's supported version echoed", init["protocolVersion"])
	}
	if _, ok := init["capabilities"].(map[string]any)["tools"]; !ok {
		t.Error("the tools capability is not advertised")
	}

	// A notification gets no reply; the next response must be for id 2.
	s.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	s.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	list := s.recv()
	if list["id"].(float64) != 2 {
		t.Fatalf("got a reply to a notification: %v", list)
	}
	tools := list["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 3 || tools[0].(map[string]any)["name"] != "echo" {
		t.Errorf("tools = %v", tools)
	}

	s.send(`{"jsonrpc":"2.0","id":"a","method":"tools/call","params":{"name":"echo","arguments":{"x":1}}}`)
	resp := s.recv()
	if got, isErr := text(resp); got != `got {"x":1}` || isErr || resp["id"] != "a" {
		t.Errorf("echo = %q, isError=%v, id=%v", got, isErr, resp["id"])
	}

	// A failing tool is a result the model can read, not a protocol error.
	s.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fail"}}`)
	resp = s.recv()
	if got, isErr := text(resp); got != "target is not valid" || !isErr || resp["error"] != nil {
		t.Errorf("fail = %q, isError=%v, error=%v", got, isErr, resp["error"])
	}

	s.in.Close()
	if err := <-s.done; err != nil {
		t.Errorf("Serve returned %v at end of input", err)
	}
}

func TestProtocolErrors(t *testing.T) {
	s := start(t, server())
	cases := []struct {
		msg  string
		code float64
	}{
		{`{not json`, -32700},
		{`{"jsonrpc":"2.0","id":1,"method":"resources/list"}`, -32601},
		{`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"nope"}}`, -32602},
	}
	for _, c := range cases {
		s.send(c.msg)
		e, ok := s.recv()["error"].(map[string]any)
		if !ok || e["code"].(float64) != c.code {
			t.Errorf("%s -> error %v; want code %v", c.msg, e, c.code)
		}
	}
	// An unknown protocol version falls back to the newest one supported.
	s.send(`{"jsonrpc":"2.0","id":3,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)
	if v := s.recv()["result"].(map[string]any)["protocolVersion"]; v != versions[0] {
		t.Errorf("protocolVersion = %v; want %s", v, versions[0])
	}
	s.in.Close()
}

func TestCallsRunConcurrentlyAndCanBeCancelled(t *testing.T) {
	s := start(t, server())
	s.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait"}}`)
	// The slow call must not block this one.
	s.send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if resp := s.recv(); resp["id"].(float64) != 2 {
		t.Fatalf("ping was blocked behind a running tool call: %v", resp)
	}
	s.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	resp := s.recv()
	if got, isErr := text(resp); resp["id"].(float64) != 1 || !isErr || !strings.Contains(got, "cancelled") {
		t.Errorf("cancelled call = %v", resp)
	}
	s.in.Close()
}

func TestObserveSeesHandshakeListingAndCalls(t *testing.T) {
	srv := server()
	events := make(chan Event, 8)
	srv.Observe = func(e Event) { events <- e }
	s := start(t, srv)
	next := func() Event {
		t.Helper()
		select {
		case e := <-events:
			return e
		case <-time.After(5 * time.Second):
			t.Fatal("no event within 5s")
			return Event{}
		}
	}

	s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"test-client","version":"9.9"}}}`)
	s.recv()
	if e := next(); e.Kind != "initialize" || e.ClientName != "test-client" || e.ClientVersion != "9.9" || e.Protocol != "2025-06-18" {
		t.Errorf("handshake event = %+v", e)
	}

	s.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	s.recv()
	if e := next(); e.Kind != "tools/list" {
		t.Errorf("listing event = %+v", e)
	}

	s.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"x":1}}}`)
	s.recv()
	if e := next(); e.Kind != "tools/call" || e.Tool != "echo" || e.Err != nil || string(e.Args) != `{"x":1}` || e.Started.IsZero() {
		t.Errorf("call event = %+v", e)
	}

	s.send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fail"}}`)
	s.recv()
	if e := next(); e.Tool != "fail" || e.Err == nil {
		t.Errorf("failed call event = %+v", e)
	}

	// A call to a tool the server does not have is not a call to observe.
	s.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"nope"}}`)
	s.recv()
	select {
	case e := <-events:
		t.Errorf("unexpected event for an unknown tool: %+v", e)
	case <-time.After(100 * time.Millisecond):
	}

	s.in.Close()
	<-s.done
}

// described starts a server that offers one tool of each kind and returns
// how a client speaking version is told about them.
func described(t *testing.T, version string) map[string]map[string]any {
	t.Helper()
	obj := map[string]any{"type": "object"}
	noop := func(context.Context, json.RawMessage) (string, error) { return "{}", nil }
	s := start(t, &Server{Name: "ot", Tools: []Tool{
		{Name: "look", Title: "Look something up", Description: "d", InputSchema: obj, ReadOnly: true, Local: true, Handler: noop},
		{Name: "add", Description: "d", InputSchema: obj, Additive: true, Handler: noop},
		{Name: "anything", Description: "d", InputSchema: obj, Handler: noop},
	}})
	if version != "" {
		s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + version + `"}}`)
		s.recv()
	}
	s.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	out := map[string]map[string]any{}
	for _, raw := range s.recv()["result"].(map[string]any)["tools"].([]any) {
		tool := raw.(map[string]any)
		out[tool["name"].(string)] = tool
	}
	s.in.Close()
	<-s.done
	return out
}

func TestToolsCarryHintsForClientsThatKnowThem(t *testing.T) {
	tools := described(t, "2025-11-25")
	hints := func(name string) map[string]any { return tools[name]["annotations"].(map[string]any) }

	look := hints("look")
	if look["readOnlyHint"] != true || look["openWorldHint"] != false || look["title"] != "Look something up" {
		t.Errorf("look: %v", look)
	}
	// Whether a tool destroys anything is only asked of one that changes something.
	if _, ok := look["destructiveHint"]; ok {
		t.Errorf("a read-only tool says whether it is destructive: %v", look)
	}
	if tools["look"]["title"] != "Look something up" {
		t.Errorf("look has no title of its own: %v", tools["look"])
	}
	if add := hints("add"); add["readOnlyHint"] != false || add["destructiveHint"] != false || add["openWorldHint"] != true {
		t.Errorf("add: %v", add)
	}
	// With nothing said, a client must assume the worst.
	if h := hints("anything"); h["readOnlyHint"] != false || h["destructiveHint"] != true || h["openWorldHint"] != true {
		t.Errorf("anything: %v", h)
	}

	// The first revision knew none of this, and neither does a client that
	// never said which it speaks.
	for _, version := range []string{"2024-11-05", ""} {
		old := described(t, version)["look"]
		if len(old) != 3 {
			t.Errorf("for %q, a tool is described with %v; want name, description and inputSchema alone", version, old)
		}
	}
	// Hints came before titles.
	mid := described(t, "2025-03-26")["look"]
	if mid["annotations"] == nil || mid["title"] != nil {
		t.Errorf("for 2025-03-26: %v", mid)
	}
}

func TestStructuredResults(t *testing.T) {
	obj := map[string]any{"type": "object"}
	server := &Server{Name: "ot", Tools: []Tool{
		{Name: "object", InputSchema: obj, Structured: true,
			Handler: func(context.Context, json.RawMessage) (string, error) { return `{"n": 1}`, nil }},
		{Name: "list", InputSchema: obj, Structured: true,
			Handler: func(context.Context, json.RawMessage) (string, error) { return `[1, 2]`, nil }},
		{Name: "text", InputSchema: obj,
			Handler: func(context.Context, json.RawMessage) (string, error) { return `{"n": 1}`, nil }},
		{Name: "fails", InputSchema: obj, Structured: true,
			Handler: func(context.Context, json.RawMessage) (string, error) { return `{"n": 1}`, errors.New("no") }},
	}}
	call := func(version, tool string) map[string]any {
		s := start(t, server)
		defer func() { s.in.Close(); <-s.done }()
		s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + version + `"}}`)
		s.recv()
		s.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + tool + `"}}`)
		return s.recv()["result"].(map[string]any)
	}

	res := call("2025-06-18", "object")
	if got, _ := res["structuredContent"].(map[string]any); got["n"] != float64(1) {
		t.Errorf("structuredContent = %v", res["structuredContent"])
	}
	// The same result stays readable as text, for a model that reads that.
	if got := res["content"].([]any)[0].(map[string]any)["text"]; got != `{"n": 1}` {
		t.Errorf("text = %v", got)
	}
	for _, c := range []struct{ version, tool, why string }{
		{"2025-06-18", "list", "a structured result is an object, never a list"},
		{"2025-06-18", "text", "the tool did not say its text is an object"},
		{"2025-06-18", "fails", "a failed call has no result"},
		{"2025-03-26", "object", "that revision has no structured results"},
	} {
		if res := call(c.version, c.tool); res["structuredContent"] != nil {
			t.Errorf("%s for %s has structuredContent %v: %s", c.tool, c.version, res["structuredContent"], c.why)
		}
	}
}

func TestProgress(t *testing.T) {
	obj := map[string]any{"type": "object"}
	server := &Server{Name: "ot", Tools: []Tool{{Name: "steps", InputSchema: obj,
		Handler: func(ctx context.Context, _ json.RawMessage) (string, error) {
			Progress(ctx, 1, 2, "first done")
			Progress(ctx, 2, 2, "")
			return "done", nil
		}}}}
	s := start(t, server)
	s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	s.recv()

	// The token goes back exactly as it came, here a number.
	s.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"steps","_meta":{"progressToken":7}}}`)
	first, second, result := s.recv(), s.recv(), s.recv()
	p := first["params"].(map[string]any)
	if first["method"] != "notifications/progress" || first["id"] != nil ||
		p["progressToken"] != float64(7) || p["progress"] != float64(1) || p["total"] != float64(2) || p["message"] != "first done" {
		t.Errorf("first progress = %v", first)
	}
	if p := second["params"].(map[string]any); p["progress"] != float64(2) || p["message"] != nil {
		t.Errorf("second progress = %v", second)
	}
	if got, _ := text(result); got != "done" {
		t.Errorf("result = %v", result)
	}

	// A client that did not ask hears nothing but the result.
	s.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"steps"}}`)
	if got := s.recv(); got["id"] != float64(3) {
		t.Errorf("unasked-for progress: %v", got)
	}
	s.in.Close()
	<-s.done
}

func TestNewestRevisionIsOffered(t *testing.T) {
	s := start(t, server())
	// A revision the server has never heard of gets its newest in reply.
	s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2099-01-01"}}`)
	if got := s.recv()["result"].(map[string]any)["protocolVersion"]; got != versions[0] {
		t.Errorf("protocolVersion = %v; want %s", got, versions[0])
	}
	s.in.Close()
	<-s.done
	for i := 1; i < len(versions); i++ {
		if versions[i-1] <= versions[i] {
			t.Errorf("versions are not newest first: %v", versions)
		}
	}
}

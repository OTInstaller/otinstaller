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

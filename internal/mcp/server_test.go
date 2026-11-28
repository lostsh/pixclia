package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

// client drives a server over pipes, like an MCP host does.
type client struct {
	t   *testing.T
	in  io.WriteCloser
	out *bufio.Scanner
}

func (c *client) send(msg string) {
	if _, err := io.WriteString(c.in, msg+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) recv() map[string]any {
	if !c.out.Scan() {
		c.t.Fatal("no response")
	}
	var m map[string]any
	if err := json.Unmarshal(c.out.Bytes(), &m); err != nil {
		c.t.Fatalf("bad response %q: %v", c.out.Text(), err)
	}
	return m
}

func start(t *testing.T, s *Server) (*client, chan error) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := s.Serve(context.Background(), inR, outW)
		outW.Close()
		done <- err
	}()
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	return &client{t: t, in: inW, out: sc}, done
}

func TestProtocol(t *testing.T) {
	s := &Server{Name: "test", Version: "1", Instructions: "be nice", Tools: []Tool{
		{Name: "echo", Description: "echo", InputSchema: json.RawMessage(`{"type":"object"}`),
			Handler: func(_ context.Context, a json.RawMessage) (*Result, error) {
				var v map[string]any
				json.Unmarshal(a, &v)
				return JSONResult(v)
			}},
		{Name: "fail", Description: "fails", InputSchema: json.RawMessage(`{"type":"object"}`),
			Handler: func(context.Context, json.RawMessage) (*Result, error) { return nil, errors.New("boom") }},
		{Name: "panic", Description: "panics", InputSchema: json.RawMessage(`{"type":"object"}`),
			Handler: func(context.Context, json.RawMessage) (*Result, error) { panic("oops") }},
	}}
	c, done := start(t, s)

	c.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	r := c.recv()
	res := r["result"].(map[string]any)
	if res["protocolVersion"] != "2025-06-18" || res["instructions"] != "be nice" || res["capabilities"].(map[string]any)["tools"] == nil {
		t.Fatalf("initialize: %v", r)
	}
	c.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	// An unknown protocol version gets the newest supported one.
	c.send(`{"jsonrpc":"2.0","id":"x","method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)
	if r := c.recv(); r["id"] != "x" || r["result"].(map[string]any)["protocolVersion"] != ProtocolVersions[0] {
		t.Fatalf("version negotiation: %v", r)
	}
	c.send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if r := c.recv(); r["id"] != 2.0 || r["result"] == nil {
		t.Fatalf("ping: %v", r)
	}
	c.send(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	tools := c.recv()["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 3 || tools[0].(map[string]any)["inputSchema"] == nil {
		t.Fatalf("tools/list: %v", tools)
	}
	c.send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"echo","arguments":{"a":1}}}`)
	r = c.recv()["result"].(map[string]any)
	if r["structuredContent"].(map[string]any)["a"] != 1.0 || r["isError"] != nil {
		t.Fatalf("call: %v", r)
	}
	c.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"fail","arguments":{}}}`)
	r = c.recv()["result"].(map[string]any)
	if r["isError"] != true || !strings.Contains(r["content"].([]any)[0].(map[string]any)["text"].(string), "boom") {
		t.Fatalf("tool error: %v", r)
	}
	c.send(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"panic"}}`)
	if r := c.recv()["result"].(map[string]any); r["isError"] != true {
		t.Fatalf("panic not contained: %v", r)
	}
	c.send(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"nope"}}`)
	if r := c.recv(); r["error"].(map[string]any)["code"] != float64(codeInvalidParams) {
		t.Fatalf("unknown tool: %v", r)
	}
	c.send(`{"jsonrpc":"2.0","id":8,"method":"resources/list"}`)
	if r := c.recv(); r["error"].(map[string]any)["code"] != float64(codeMethodNotFound) {
		t.Fatalf("unknown method: %v", r)
	}
	c.send(`{not json`)
	if r := c.recv(); r["error"].(map[string]any)["code"] != float64(codeParse) {
		t.Fatalf("parse error: %v", r)
	}
	c.in.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

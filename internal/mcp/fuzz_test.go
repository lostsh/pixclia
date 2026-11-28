package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

// FuzzServe feeds arbitrary input to the JSON-RPC loop (see
// docs/security.md): it must answer or ignore every line, never panic,
// and return when the input ends.
func FuzzServe(f *testing.F) {
	for _, s := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"a","method":"ping"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"x":[1,2]}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"panic"}}`,
		`[{"jsonrpc":"2.0","id":5,"method":"ping"}]`,
		"\n\n{\"jsonrpc\":\"2.0\",\"id\":null,\"method\":\"nope\"}\n",
	} {
		f.Add([]byte(s))
	}
	tools := []Tool{
		{Name: "echo", Description: "echo", InputSchema: json.RawMessage(`{"type":"object"}`),
			Handler: func(_ context.Context, a json.RawMessage) (*Result, error) {
				var v any
				json.Unmarshal(a, &v)
				return JSONResult(v)
			}},
		{Name: "panic", Description: "panics", InputSchema: json.RawMessage(`{"type":"object"}`),
			Handler: func(context.Context, json.RawMessage) (*Result, error) { panic("boom") }},
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		s := &Server{Name: "fuzz", Version: "1", Tools: tools}
		var out bytes.Buffer
		if err := s.Serve(context.Background(), bytes.NewReader(data), &out); err != nil {
			t.Fatal(err)
		}
		// Every response is one JSON value per line.
		for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
			if len(line) > 0 && !json.Valid(line) {
				t.Fatalf("invalid response line %q", line)
			}
		}
	})
}

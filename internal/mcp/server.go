// Package mcp implements a Model Context Protocol server over stdio
// (JSON-RPC 2.0, one JSON message per line), with the standard library
// only. It supports what a tool server needs: initialize (with protocol
// version negotiation), notifications/initialized, ping, tools/list and
// tools/call, plus notifications/cancelled (ignored: tools run to
// completion, and the result of a cancelled request is dropped).
//
// Requests are handled concurrently, so a long edit does not block a
// ping; responses are written whole, one per line, under a lock.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
)

// ProtocolVersions are the MCP revisions this server speaks, newest first.
// The server answers with the client's version when it is listed, and
// with the newest otherwise (the client then decides whether to go on).
var ProtocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// Tool is one tool exposed by the server.
type Tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations map[string]any  `json:"annotations,omitempty"`
	// Handler runs the tool. A returned error becomes a tool result with
	// isError true (the model sees the message and can correct itself);
	// protocol errors are reserved for malformed requests.
	Handler func(ctx context.Context, args json.RawMessage) (*Result, error) `json:"-"`
}

// Content is one item of a tool result.
type Content struct {
	Type     string `json:"type"` // "text" or "image"
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"` // base64 for images
	MimeType string `json:"mimeType,omitempty"`
}

// Result is a tool result.
type Result struct {
	Content           []Content `json:"content"`
	StructuredContent any       `json:"structuredContent,omitempty"`
	IsError           bool      `json:"isError,omitempty"`
}

// JSONResult returns a result whose text is v as compact JSON, also given
// as structured content (clients that read either get the same data).
func JSONResult(v any) (*Result, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	r := &Result{Content: []Content{{Type: "text", Text: string(b)}}}
	// structuredContent must be an object.
	if len(b) > 0 && b[0] == '{' {
		r.StructuredContent = json.RawMessage(b)
	}
	return r, nil
}

// Server is an MCP server.
type Server struct {
	Name, Version string
	// Instructions are sent at initialize: how to use the tools well.
	Instructions string
	Tools        []Tool

	mu   sync.Mutex // guards writes to out
	out  io.Writer
	wg   sync.WaitGroup
	busy chan struct{} // bounds concurrent tool calls
}

// Input limits (docs/security.md): a longer line is answered with a parse
// error and skipped; past MaxConcurrentCalls running tool calls, reading
// pauses until one finishes.
const (
	MaxLineBytes       = 16 << 20
	MaxConcurrentCalls = 16
)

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

// JSON-RPC error codes.
const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

// Serve reads requests from in until EOF (or ctx is done) and writes
// responses to out. It waits for running tool calls before returning.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s.out = out
	s.busy = make(chan struct{}, MaxConcurrentCalls)
	r := bufio.NewReaderSize(in, 1<<20)
	defer s.wg.Wait()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, long, err := readLine(r)
		if long {
			s.reply(nil, nil, &rpcError{codeParse, fmt.Sprintf("message longer than %d bytes", MaxLineBytes)})
		} else if len(bytes.TrimSpace(line)) > 0 {
			s.handleLine(ctx, line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// readLine reads up to and including the next newline. A line longer than
// MaxLineBytes is consumed and dropped (long is set) without buffering it.
func readLine(r *bufio.Reader) (line []byte, long bool, err error) {
	for {
		frag, e := r.ReadSlice('\n')
		if !long {
			if len(line)+len(frag) > MaxLineBytes {
				line, long = nil, true
			} else {
				line = append(line, frag...)
			}
		}
		if e != bufio.ErrBufferFull {
			return line, long, e
		}
	}
}

func (s *Server) send(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		b, _ = json.Marshal(response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32603, err.Error()}})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.out.Write(append(b, '\n'))
}

func (s *Server) reply(id json.RawMessage, result any, e *rpcError) {
	if id == nil {
		id = json.RawMessage("null")
	}
	s.send(response{JSONRPC: "2.0", ID: id, Result: result, Error: e})
}

func (s *Server) handleLine(ctx context.Context, line []byte) {
	line = bytes.TrimSpace(line)
	if line[0] == '[' { // JSON-RPC batches were removed from MCP in 2025-06-18
		s.reply(nil, nil, &rpcError{codeInvalidRequest, "batch requests are not supported"})
		return
	}
	var req request
	if err := json.Unmarshal(line, &req); err != nil {
		s.reply(nil, nil, &rpcError{codeParse, "parse error: " + err.Error()})
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		if req.ID != nil && req.Method == "" {
			return // a response to something we never sent; ignore
		}
		s.reply(req.ID, nil, &rpcError{codeInvalidRequest, "invalid request"})
		return
	}
	isNotification := req.ID == nil
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		v := ProtocolVersions[0]
		if slices.Contains(ProtocolVersions, p.ProtocolVersion) {
			v = p.ProtocolVersion
		}
		res := map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": s.Name, "version": s.Version},
		}
		if s.Instructions != "" {
			res["instructions"] = s.Instructions
		}
		s.reply(req.ID, res, nil)
	case "ping":
		if !isNotification {
			s.reply(req.ID, map[string]any{}, nil)
		}
	case "tools/list":
		s.reply(req.ID, map[string]any{"tools": s.Tools}, nil)
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			s.reply(req.ID, nil, &rpcError{codeInvalidParams, "invalid params: " + err.Error()})
			return
		}
		i := slices.IndexFunc(s.Tools, func(t Tool) bool { return t.Name == p.Name })
		if i < 0 {
			s.reply(req.ID, nil, &rpcError{codeInvalidParams, fmt.Sprintf("unknown tool %q", p.Name)})
			return
		}
		if len(p.Arguments) == 0 || string(p.Arguments) == "null" {
			p.Arguments = json.RawMessage("{}")
		}
		tool := s.Tools[i]
		s.busy <- struct{}{}
		s.wg.Add(1)
		go func() {
			defer func() { <-s.busy }()
			defer s.wg.Done()
			res, err := s.call(ctx, tool, p.Arguments)
			if err != nil {
				res = &Result{Content: []Content{{Type: "text", Text: err.Error()}}, IsError: true}
				if b, ok := errorJSON(err); ok {
					res.Content[0].Text = `{"error":` + string(b) + "}"
				}
			}
			s.reply(req.ID, res, nil)
		}()
	default:
		if len(req.Method) > 14 && req.Method[:14] == "notifications/" {
			return // initialized, cancelled, ...: nothing to do
		}
		if !isNotification {
			s.reply(req.ID, nil, &rpcError{codeMethodNotFound, "method not found: " + req.Method})
		}
	}
}

// call runs a handler, turning a panic into a tool error so one bad
// input cannot take the server down.
func (s *Server) call(ctx context.Context, t Tool, args json.RawMessage) (res *Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			res, err = nil, fmt.Errorf("internal error in %s: %v", t.Name, r)
		}
	}()
	return t.Handler(ctx, args)
}

// errorJSON lets an error type provide its own JSON form (e.g. pixclia's
// {"code","message","hint"}).
func errorJSON(err error) ([]byte, bool) {
	var m json.Marshaler
	if errors.As(err, &m) {
		b, e := m.MarshalJSON()
		return b, e == nil
	}
	return nil, false
}

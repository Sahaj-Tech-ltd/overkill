// Package toolsmcp serves Overkill's own agent tools to other agents
// (Claude Code, Codex) over the Model Context Protocol on stdio.
//
// The tools are the same ones Overkill's built-in agent uses: memory,
// alarms, standing orders, playbooks, journal, canvas, TTS, image
// generation, messaging gateways and so on. Tools that duplicate what the
// calling agent already has (shell, file editing, grep, git) are left out
// by the caller through Filter.
package toolsmcp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"sort"
	"strings"
	"sync"
)

// Tool is the subset of tools.Tool the server needs.
type Tool interface {
	Name() string
	Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error)
}

// Catalog resolves tools by name.
type Catalog interface {
	List() []string
	Get(name string) (Tool, error)
}

const maxLine = 16 * 1024 * 1024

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

// Server is a stdio MCP server over a tool catalog.
type Server struct {
	Name    string
	Catalog Catalog
	// Filter returns false for tools that must not be offered.
	Filter func(name string) bool

	writeMu    sync.Mutex
	cancelMu   sync.Mutex
	cancellers map[string]context.CancelFunc
}

// Serve handles requests until input closes.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.cancellers = map[string]context.CancelFunc{}
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), maxLine)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			s.write(out, response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error"}})
			continue
		}
		if len(req.ID) == 0 {
			s.notification(req)
			continue
		}
		if req.Method == "tools/call" {
			callCtx, callCancel := context.WithCancel(ctx)
			key := string(req.ID)
			s.setCanceller(key, callCancel)
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer callCancel()
				defer s.setCanceller(key, nil)
				s.write(out, s.call(callCtx, req))
			}()
			continue
		}
		s.write(out, s.handle(req))
	}
	return scanner.Err()
}

func (s *Server) setCanceller(key string, cancel context.CancelFunc) {
	s.cancelMu.Lock()
	defer s.cancelMu.Unlock()
	if cancel == nil {
		delete(s.cancellers, key)
		return
	}
	s.cancellers[key] = cancel
}

func (s *Server) notification(req request) {
	if req.Method != "notifications/cancelled" {
		return
	}
	var params struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(req.Params, &params) != nil {
		return
	}
	s.cancelMu.Lock()
	cancel := s.cancellers[string(params.RequestID)]
	s.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Server) write(out io.Writer, resp response) {
	data, err := json.Marshal(resp)
	if err != nil {
		data, _ = json.Marshal(response{JSONRPC: "2.0", ID: resp.ID, Error: &rpcError{Code: -32603, Message: "encode failed"}})
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, _ = out.Write(append(data, '\n'))
}

func (s *Server) handle(req request) response {
	resp := response{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		version := params.ProtocolVersion
		if version == "" {
			version = "2024-11-05"
		}
		name := s.Name
		if name == "" {
			name = "overkill"
		}
		resp.Result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": name, "version": "1.0.0"},
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": s.Definitions()}
	default:
		resp.Error = &rpcError{Code: -32601, Message: "method not found: " + req.Method}
	}
	return resp
}

// Names returns the offered tool names, sorted.
func (s *Server) Names() []string {
	var names []string
	for _, name := range s.Catalog.List() {
		if s.Filter != nil && !s.Filter(name) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

var openSchema = json.RawMessage(`{"type":"object","additionalProperties":true}`)

// Definitions builds the MCP tool list.
func (s *Server) Definitions() []map[string]any {
	defs := []map[string]any{}
	for _, name := range s.Names() {
		tool, err := s.Catalog.Get(name)
		if err != nil || tool == nil {
			continue
		}
		description := "Overkill tool: " + name
		if described, ok := tool.(interface{ Description() string }); ok && described.Description() != "" {
			description = described.Description()
		}
		schema := openSchema
		if described, ok := tool.(interface{ Schema() json.RawMessage }); ok && len(described.Schema()) > 0 {
			schema = normalizeSchema(described.Schema())
		}
		defs = append(defs, map[string]any{"name": name, "description": description, "inputSchema": schema})
	}
	return defs
}

// MCP requires an object schema at the top level.
func normalizeSchema(raw json.RawMessage) json.RawMessage {
	var probe map[string]any
	if json.Unmarshal(raw, &probe) != nil {
		return openSchema
	}
	if t, _ := probe["type"].(string); t != "object" {
		return openSchema
	}
	return raw
}

func (s *Server) call(ctx context.Context, req request) response {
	resp := response{JSONRPC: "2.0", ID: req.ID}
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		resp.Error = &rpcError{Code: -32602, Message: "invalid params"}
		return resp
	}
	if s.Filter != nil && !s.Filter(params.Name) {
		resp.Result = result("Unknown tool: "+params.Name, true)
		return resp
	}
	tool, err := s.Catalog.Get(params.Name)
	if err != nil || tool == nil {
		resp.Result = result("Unknown tool: "+params.Name, true)
		return resp
	}
	args := params.Arguments
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	out, err := tool.Execute(ctx, args)
	if err != nil {
		resp.Result = result(err.Error(), true)
		return resp
	}
	resp.Result = result(textOf(out), false)
	return resp
}

// textOf unwraps a JSON string result; other JSON is returned as-is.
func textOf(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	if len(raw) == 0 {
		return "ok"
	}
	return string(raw)
}

func result(text string, isError bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isError}
}

package claudecode

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// MCPServerName is the server name Claude Code sees.
const MCPServerName = "overkill-accounts"

// DefaultDelegateTimeout bounds one delegated task.
const DefaultDelegateTimeout = 30 * time.Minute

const maxMCPLine = 16 * 1024 * 1024

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// MCPServer exposes the sub-account pool to the main account over stdio.
type MCPServer struct {
	Pool       *Pool
	WorkDir    string
	Timeout    time.Duration
	writeMu    sync.Mutex
	cancelMu   sync.Mutex
	cancellers map[string]context.CancelFunc
}

// Serve handles requests until input closes. Calls run concurrently so the main
// account can drive both sub-accounts at the same time.
func (s *MCPServer) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.cancellers = make(map[string]context.CancelFunc)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), maxMCPLine)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			s.write(out, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error"}})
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

func (s *MCPServer) setCanceller(key string, cancel context.CancelFunc) {
	s.cancelMu.Lock()
	defer s.cancelMu.Unlock()
	if cancel == nil {
		delete(s.cancellers, key)
		return
	}
	s.cancellers[key] = cancel
}

func (s *MCPServer) notification(req rpcRequest) {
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

func (s *MCPServer) write(out io.Writer, resp rpcResponse) {
	data, err := json.Marshal(resp)
	if err != nil {
		data, _ = json.Marshal(rpcResponse{JSONRPC: "2.0", ID: resp.ID, Error: &rpcError{Code: -32603, Message: "encode failed"}})
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, _ = out.Write(append(data, '\n'))
}

func (s *MCPServer) handle(req rpcRequest) rpcResponse {
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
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
		resp.Result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": MCPServerName, "version": "1.0.0"},
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": toolDefinitions()}
	default:
		resp.Error = &rpcError{Code: -32601, Message: "method not found: " + req.Method}
	}
	return resp
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "list_accounts",
			"description": "List the Claude Code sub-accounts available for delegation.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "delegate",
			"description": "Run a self-contained task on a separate Claude Code sub-account and return its final answer. The sub-agent has no access to this conversation, so include all needed context. Call several times at once to work in parallel; give parallel tasks separate files.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"task"},
				"properties": map[string]any{
					"task":    map[string]any{"type": "string", "description": "Complete instructions for the sub-agent."},
					"account": map[string]any{"type": "string", "description": "Sub-account name. Omit to pick the least busy."},
					"cwd":     map[string]any{"type": "string", "description": "Absolute working directory. Defaults to the main session's directory."},
					"model":   map[string]any{"type": "string", "description": "Optional model override."},
				},
			},
		},
	}
}

func (s *MCPServer) call(ctx context.Context, req rpcRequest) rpcResponse {
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		resp.Error = &rpcError{Code: -32602, Message: "invalid params"}
		return resp
	}
	switch params.Name {
	case "list_accounts":
		type entry struct {
			Name  string `json:"name"`
			Model string `json:"model,omitempty"`
		}
		var entries []entry
		for _, account := range s.Pool.Accounts() {
			entries = append(entries, entry{Name: account.Name, Model: account.Model})
		}
		data, _ := json.Marshal(entries)
		resp.Result = toolResult(string(data), false)
	case "delegate":
		resp.Result = s.delegate(ctx, params.Arguments)
	default:
		resp.Error = &rpcError{Code: -32602, Message: "unknown tool: " + params.Name}
	}
	return resp
}

func (s *MCPServer) delegate(ctx context.Context, raw json.RawMessage) map[string]any {
	var args struct {
		Task    string `json:"task"`
		Account string `json:"account"`
		Cwd     string `json:"cwd"`
		Model   string `json:"model"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolResult("invalid arguments: "+err.Error(), true)
	}
	workDir := args.Cwd
	if workDir == "" {
		workDir = s.WorkDir
	}
	if info, err := os.Stat(workDir); err != nil || !info.IsDir() {
		return toolResult(fmt.Sprintf("working directory %q does not exist", workDir), true)
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = DefaultDelegateTimeout
	}
	result, err := s.Pool.Delegate(ctx, args.Account, RunRequest{Prompt: args.Task, WorkDir: workDir, Model: args.Model, Timeout: timeout})
	if err != nil {
		return toolResult("delegation failed: "+err.Error(), true)
	}
	text := fmt.Sprintf("[account: %s, turns: %d, %.1fs]\n%s", result.Account, result.NumTurns, float64(result.DurationMs)/1000, result.Text)
	return toolResult(text, result.IsError)
}

func toolResult(text string, isError bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": isError,
	}
}

// MCPConfig returns a Claude Code --mcp-config document that launches this
// executable as the delegation server.
func MCPConfig(executable string) ([]byte, error) {
	return json.MarshalIndent(map[string]any{
		"mcpServers": map[string]any{
			MCPServerName: map[string]any{
				"type":    "stdio",
				"command": executable,
				"args":    []string{"claude", "mcp"},
			},
		},
	}, "", "  ")
}

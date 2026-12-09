package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// acpFixture is an OpenAI-compatible endpoint: RUN_TOOL gets an fs write
// tool call, a tool result gets "Tool finished.", anything else a greeting.
func acpFixture(t *testing.T) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream   bool `json:"stream"`
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
			Tools []any `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if !body.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"x","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(v any) {
			data, _ := json.Marshal(v)
			fmt.Fprintf(w, "data: %s\n\n", data)
		}
		last, content := "", ""
		if n := len(body.Messages); n > 0 {
			last, content = body.Messages[n-1].Role, fmt.Sprint(body.Messages[n-1].Content)
		}
		switch {
		case last == "tool":
			send(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "Tool finished."}, "finish_reason": "stop"}}})
		case last == "user" && strings.Contains(content, "RUN_TOOL") && len(body.Tools) > 0:
			send(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "call_e2e", "type": "function", "function": map[string]any{"name": "fs", "arguments": `{"action":"write","path":"e2e.txt","content":"written over stdio"}`}}}}, "finish_reason": "tool_calls"}}})
		default:
			send(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "Hello over stdio."}, "finish_reason": "stop"}}})
		}
		send(map[string]any{"choices": []any{}, "usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5}})
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	return server
}

// stdioPeer drives one `overkill acp stdio` process.
// syncBuffer collects a child process's stderr. exec copies into it from its
// own goroutine while the test reads it, so both sides take the same lock.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type stdioPeer struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	frames chan map[string]any
	stderr *syncBuffer
	nextID int
	notes  []map[string]any
	asked  []map[string]any
}

func startStdioPeer(t *testing.T, binary, home, workspace string) *stdioPeer {
	cmd := exec.Command(binary, "acp", "stdio")
	cmd.Dir = workspace
	cmd.Env = append(os.Environ(), "OVERKILL_HOME="+home, "DATABASE_URL=", "OVERKILL_NO_HALLUSCAN=1", "NO_COLOR=1")
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	stderr := &syncBuffer{}
	cmd.Stderr = stderr
	require.NoError(t, cmd.Start())
	p := &stdioPeer{t: t, cmd: cmd, stdin: stdin, frames: make(chan map[string]any, 256), stderr: stderr}
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 1<<20), 64<<20)
		for scanner.Scan() {
			var frame map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil || frame["jsonrpc"] != "2.0" {
				t.Errorf("stdout is not protocol-only; got line %q", scanner.Text())
				continue
			}
			p.frames <- frame
		}
		close(p.frames)
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
		}
	})
	return p
}

func (p *stdioPeer) write(v any) {
	data, err := json.Marshal(v)
	require.NoError(p.t, err)
	_, err = p.stdin.Write(append(data, '\n'))
	require.NoError(p.t, err)
}

// call sends a request and pumps frames until its response arrives,
// answering permission requests with allow_once.
func (p *stdioPeer) call(method string, params any) map[string]any {
	p.t.Helper()
	p.nextID++
	id := float64(p.nextID)
	p.write(map[string]any{"jsonrpc": "2.0", "id": p.nextID, "method": method, "params": params})
	deadline := time.After(3 * time.Minute)
	for {
		select {
		case frame, ok := <-p.frames:
			if !ok {
				p.t.Fatalf("agent exited during %s; stderr:\n%s", method, p.stderr.String())
			}
			switch {
			case frame["method"] == "session/update":
				p.notes = append(p.notes, frame["params"].(map[string]any)["update"].(map[string]any))
			case frame["method"] == "session/request_permission":
				params := frame["params"].(map[string]any)
				p.asked = append(p.asked, params)
				p.write(map[string]any{"jsonrpc": "2.0", "id": frame["id"], "result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow_once"}}})
			case frame["id"] == id:
				return frame
			default:
				p.t.Fatalf("unexpected frame %v", frame)
			}
		case <-deadline:
			p.t.Fatalf("timed out waiting for %s; stderr:\n%s", method, p.stderr.String())
		}
	}
}

func (p *stdioPeer) result(method string, params any) map[string]any {
	p.t.Helper()
	frame := p.call(method, params)
	require.Nil(p.t, frame["error"], "%s: %v\nstderr:\n%s", method, frame["error"], p.stderr.String())
	result, _ := frame["result"].(map[string]any)
	return result
}

func (p *stdioPeer) takeNotes() []map[string]any {
	out := p.notes
	p.notes = nil
	return out
}

func noteKinds(notes []map[string]any) []string {
	var out []string
	for _, n := range notes {
		out = append(out, n["sessionUpdate"].(string))
	}
	return out
}

func noteText(notes []map[string]any, kind string) string {
	var b strings.Builder
	for _, n := range notes {
		if n["sessionUpdate"] == kind {
			if c, ok := n["content"].(map[string]any); ok {
				b.WriteString(fmt.Sprint(c["text"]))
			}
		}
	}
	return b.String()
}

// TestACPStdioEndToEnd builds the overkill binary and drives
// `overkill acp stdio` over real stdin/stdout with a fixture model provider:
// initialize, session/new, streamed prompt, a tool call approved through
// session/request_permission, and session/load replay in a second process.
func TestACPStdioEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the overkill binary")
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not on PATH")
	}
	binary := filepath.Join(t.TempDir(), "overkill")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.Command(goTool, "build", "-o", binary, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	fixture := acpFixture(t)
	home := t.TempDir()
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	configTOML := fmt.Sprintf(`[agent]
default_provider = "fixture"
default_model = "gpt-4o-mini"
max_turns = 6

[[providers]]
name = "fixture"
type = "openai"
api_key = "test-only"
base_url = %q

[[providers.models]]
id = "gpt-4o-mini"
max_tokens = 128000
max_output_tokens = 4096
`, fixture.URL)
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte(configTOML), 0o600))

	p := startStdioPeer(t, binary, home, workspace)
	init := p.result("initialize", map[string]any{"protocolVersion": 2, "info": map[string]any{"name": "t3-code", "version": "e2e"}, "capabilities": map[string]any{}, "clientCapabilities": map[string]any{}})
	require.Equal(t, float64(1), init["protocolVersion"])
	require.Equal(t, true, init["agentCapabilities"].(map[string]any)["loadSession"])

	created := p.result("session/new", map[string]any{"cwd": workspace, "mcpServers": []any{}})
	sessionID := created["sessionId"].(string)
	require.NotEmpty(t, sessionID)
	require.Equal(t, "supervised", created["modes"].(map[string]any)["currentModeId"])

	resp := p.result("session/prompt", map[string]any{"sessionId": sessionID, "prompt": []any{map[string]any{"type": "text", "text": "Say hello"}}})
	require.Equal(t, "end_turn", resp["stopReason"])
	require.Equal(t, "Hello over stdio.", noteText(p.takeNotes(), "agent_message_chunk"))

	resp = p.result("session/prompt", map[string]any{"sessionId": sessionID, "prompt": []any{map[string]any{"type": "text", "text": "RUN_TOOL now"}}})
	require.Equal(t, "end_turn", resp["stopReason"])
	notes := p.takeNotes()
	require.Len(t, p.asked, 1)
	require.Equal(t, "call_e2e", p.asked[0]["toolCall"].(map[string]any)["toolCallId"])
	require.Contains(t, noteKinds(notes), "tool_call")
	require.Contains(t, noteText(notes, "agent_message_chunk"), "Tool finished.")
	data, err := os.ReadFile(filepath.Join(workspace, "e2e.txt"))
	require.NoError(t, err)
	require.Equal(t, "written over stdio", string(data))

	require.NoError(t, p.stdin.Close())
	exited := make(chan error, 1)
	go func() { exited <- p.cmd.Wait() }()
	select {
	case err := <-exited:
		require.NoError(t, err, "stderr:\n%s", p.stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatal("agent did not exit after stdin closed")
	}
	require.Contains(t, p.stderr.String(), "acp stdio: ready", "logs belong on stderr")

	// A second process loads the session from the file store and replays it.
	q := startStdioPeer(t, binary, home, workspace)
	q.result("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}})
	q.result("session/load", map[string]any{"sessionId": sessionID, "cwd": workspace, "mcpServers": []any{}})
	replay := q.takeNotes()
	kinds := noteKinds(replay)
	require.Contains(t, kinds, "user_message_chunk")
	require.Contains(t, kinds, "tool_call")
	require.Contains(t, noteText(replay, "user_message_chunk"), "RUN_TOOL now")
	require.Contains(t, noteText(replay, "agent_message_chunk"), "Hello over stdio.")
}

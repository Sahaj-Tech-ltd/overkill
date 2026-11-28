package stdio_test

import (
	"bufio"
	"encoding/json"
	"io"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// testClient is the client side of ACP, written from the T3 Code effect-acp
// schemas (packages/effect-acp/src/_generated/schema-v1.gen.ts): it sends
// requests, answers session/request_permission, records session/update
// notifications, and fails the test on any stdout line that is not a
// JSON-RPC frame.
type testClient struct {
	t   *testing.T
	out io.Writer

	writeMu sync.Mutex
	nextID  int

	mu       sync.Mutex
	pending  map[string]chan frame
	updates  []update
	updateCh chan update
	permits  chan permissionCall
	answer   func(permissionCall) any
	frames   int
}

type frame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// update is a decoded session/update notification.
type update struct {
	SessionID string
	Kind      string
	Raw       map[string]any
}

func (u update) text() string {
	content, _ := u.Raw["content"].(map[string]any)
	s, _ := content["text"].(string)
	return s
}

type permissionCall struct {
	SessionID string
	ToolCall  map[string]any
	Options   []map[string]any
}

func newTestClient(t *testing.T, agentOut io.Reader, agentIn io.Writer) *testClient {
	c := &testClient{t: t, out: agentIn, pending: make(map[string]chan frame), updateCh: make(chan update, 1024), permits: make(chan permissionCall, 16)}
	c.answer = func(permissionCall) any {
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}
	}
	go c.read(agentOut)
	return c
}

func (c *testClient) read(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	for scanner.Scan() {
		line := scanner.Bytes()
		var f frame
		if err := json.Unmarshal(line, &f); err != nil || f.JSONRPC != "2.0" {
			c.t.Errorf("stdout carried a non-protocol line: %q", string(line))
			continue
		}
		c.mu.Lock()
		c.frames++
		c.mu.Unlock()
		switch {
		case f.Method == "session/update":
			var n struct {
				SessionID string         `json:"sessionId"`
				Update    map[string]any `json:"update"`
			}
			if err := json.Unmarshal(f.Params, &n); err != nil {
				c.t.Errorf("bad session/update: %s", f.Params)
				continue
			}
			kind, _ := n.Update["sessionUpdate"].(string)
			u := update{SessionID: n.SessionID, Kind: kind, Raw: n.Update}
			c.mu.Lock()
			c.updates = append(c.updates, u)
			c.mu.Unlock()
			c.updateCh <- u
		case f.Method == "session/request_permission":
			var p permissionCall
			var raw struct {
				SessionID string           `json:"sessionId"`
				ToolCall  map[string]any   `json:"toolCall"`
				Options   []map[string]any `json:"options"`
			}
			if err := json.Unmarshal(f.Params, &raw); err != nil {
				c.t.Errorf("bad permission request: %s", f.Params)
				continue
			}
			p = permissionCall{SessionID: raw.SessionID, ToolCall: raw.ToolCall, Options: raw.Options}
			c.permits <- p
			c.mu.Lock()
			answer := c.answer
			c.mu.Unlock()
			go c.respond(f.ID, answer(p))
		case f.Method != "":
			c.t.Errorf("unexpected agent request %s", f.Method)
		default:
			c.mu.Lock()
			ch := c.pending[string(f.ID)]
			delete(c.pending, string(f.ID))
			c.mu.Unlock()
			if ch == nil {
				c.t.Errorf("response to unknown id %s", f.ID)
				continue
			}
			ch <- f
		}
	}
}

func (c *testClient) writeLine(v any) {
	data, err := json.Marshal(v)
	require.NoError(c.t, err)
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.out.Write(append(data, '\n'))
	require.NoError(c.t, err)
}

func (c *testClient) respond(id json.RawMessage, result any) {
	c.writeLine(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (c *testClient) setAnswer(fn func(permissionCall) any) {
	c.mu.Lock()
	c.answer = fn
	c.mu.Unlock()
}

// selectOption answers permission requests with the option of the given kind.
func selectOption(kind string) func(permissionCall) any {
	return func(p permissionCall) any {
		for _, o := range p.Options {
			if o["kind"] == kind {
				return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": o["optionId"]}}
			}
		}
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}
	}
}

// call sends a request and waits for its response.
func (c *testClient) call(method string, params any) (json.RawMessage, *rpcError) {
	c.t.Helper()
	ch := c.start(method, params)
	select {
	case f := <-ch:
		return f.Result, f.Error
	case <-time.After(60 * time.Second):
		c.t.Fatalf("timed out waiting for %s", method)
		return nil, nil
	}
}

// start sends a request and returns the channel its response arrives on.
func (c *testClient) start(method string, params any) chan frame {
	c.mu.Lock()
	c.nextID++
	id := strconv.Itoa(c.nextID)
	ch := make(chan frame, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	c.writeLine(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "method": method, "params": params})
	return ch
}

func (c *testClient) notify(method string, params any) {
	c.writeLine(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *testClient) mustCall(method string, params any, out any) {
	c.t.Helper()
	result, rpcErr := c.call(method, params)
	require.Nil(c.t, rpcErr, "%s failed: %+v", method, rpcErr)
	if out != nil {
		require.NoError(c.t, json.Unmarshal(result, out), string(result))
	}
}

// waitUpdate returns the next update matching pred.
func (c *testClient) waitUpdate(pred func(update) bool) update {
	c.t.Helper()
	deadline := time.After(60 * time.Second)
	for {
		select {
		case u := <-c.updateCh:
			if pred(u) {
				return u
			}
		case <-deadline:
			c.t.Fatal("timed out waiting for a session/update")
		}
	}
}

func (c *testClient) drainUpdates() []update {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.updates
	c.updates = nil
	for {
		select {
		case <-c.updateCh:
		default:
			return out
		}
	}
}

func kinds(updates []update) []string {
	out := make([]string, 0, len(updates))
	for _, u := range updates {
		out = append(out, u.Kind)
	}
	return out
}

func agentText(updates []update) string {
	s := ""
	for _, u := range updates {
		if u.Kind == "agent_message_chunk" {
			s += u.text()
		}
	}
	return s
}

func findTool(updates []update, kind string) []map[string]any {
	var out []map[string]any
	for _, u := range updates {
		if u.Kind == kind {
			out = append(out, u.Raw)
		}
	}
	return out
}

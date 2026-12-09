package stdio

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type echoHandler struct{ notes chan string }

func (h *echoHandler) HandleRequest(_ context.Context, method string, params json.RawMessage) (any, *RPCError, func()) {
	if method == "echo" {
		return json.RawMessage(params), nil, nil
	}
	if method == "panic" {
		panic("boom")
	}
	return nil, &RPCError{Code: CodeMethodNotFound, Message: "method not found: " + method}, nil
}

func (h *echoHandler) HandleNotification(_ context.Context, method string, _ json.RawMessage) {
	h.notes <- method
}

// rawPeer drives a Conn with raw lines and reads every frame it writes.
type rawPeer struct {
	t      *testing.T
	in     *io.PipeWriter
	frames chan map[string]any
}

func newRawPeer(t *testing.T, h Handler) *rawPeer {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	conn := NewConn(inR, outW, h, t.Logf)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = conn.Serve(ctx)
		_ = outW.Close()
	}()
	p := &rawPeer{t: t, in: inW, frames: make(chan map[string]any, 64)}
	go func() {
		scanner := bufio.NewScanner(outR)
		scanner.Buffer(make([]byte, 1<<20), 1<<20)
		for scanner.Scan() {
			var frame map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
				t.Errorf("agent wrote a non-JSON line: %q", scanner.Text())
				continue
			}
			p.frames <- frame
		}
		close(p.frames)
	}()
	t.Cleanup(func() {
		cancel()
		_ = inW.Close()
		<-done
	})
	return p
}

func (p *rawPeer) send(line string) {
	p.t.Helper()
	_, err := io.WriteString(p.in, line+"\n")
	require.NoError(p.t, err)
}

func (p *rawPeer) next() map[string]any {
	p.t.Helper()
	select {
	case f, ok := <-p.frames:
		require.True(p.t, ok, "connection closed")
		return f
	case <-time.After(5 * time.Second):
		p.t.Fatal("timed out waiting for a frame")
		return nil
	}
}

func errorCode(t *testing.T, frame map[string]any) int {
	t.Helper()
	e, ok := frame["error"].(map[string]any)
	require.True(t, ok, "expected an error frame, got %v", frame)
	return int(e["code"].(float64))
}

func TestConnMalformedFrames(t *testing.T) {
	h := &echoHandler{notes: make(chan string, 4)}
	p := newRawPeer(t, h)

	p.send("this is not json")
	f := p.next()
	require.Equal(t, CodeParseError, errorCode(t, f))
	require.Nil(t, f["id"])

	p.send(`[{"jsonrpc":"2.0","id":1,"method":"echo"}]`)
	require.Equal(t, CodeInvalidRequest, errorCode(t, p.next()))

	p.send(`{"id":2,"method":"echo","params":{}}`)
	f = p.next()
	require.Equal(t, CodeInvalidRequest, errorCode(t, f))
	require.Equal(t, float64(2), f["id"])

	p.send(`{"jsonrpc":"2.0","id":{"x":1},"method":"echo"}`)
	require.Equal(t, CodeInvalidRequest, errorCode(t, p.next()))

	p.send(`{"jsonrpc":"2.0","id":"abc","method":"nope"}`)
	f = p.next()
	require.Equal(t, CodeMethodNotFound, errorCode(t, f))
	require.Equal(t, "abc", f["id"])

	p.send(`{"jsonrpc":"2.0","id":3,"method":"panic"}`)
	require.Equal(t, CodeInternalError, errorCode(t, p.next()))

	p.send(`{"jsonrpc":"2.0","id":4}`)
	require.Equal(t, CodeInvalidRequest, errorCode(t, p.next()))

	// Blank lines are ignored; the connection keeps serving.
	p.send("")
	p.send(`{"jsonrpc":"2.0","method":"note"}`)
	require.Equal(t, "note", <-h.notes)
	p.send(`{"jsonrpc":"2.0","id":5,"method":"echo","params":{"v":1}}`)
	f = p.next()
	require.Equal(t, float64(5), f["id"])
	require.Equal(t, map[string]any{"v": float64(1)}, f["result"])
	require.Equal(t, "2.0", f["jsonrpc"])
}

func TestConnOversizedFrame(t *testing.T) {
	old := maxFrameBytes.Load()
	maxFrameBytes.Store(1024)
	t.Cleanup(func() { maxFrameBytes.Store(old) })
	p := newRawPeer(t, &echoHandler{notes: make(chan string, 1)})
	p.send(`{"jsonrpc":"2.0","id":1,"method":"echo","params":{"pad":"` + strings.Repeat("x", 4096) + `"}}`)
	require.Equal(t, CodeParseError, errorCode(t, p.next()))
	p.send(`{"jsonrpc":"2.0","id":2,"method":"echo","params":{}}`)
	require.Equal(t, float64(2), p.next()["id"])
}

func TestConnOutboundRequest(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	conn := NewConn(inR, outW, &echoHandler{notes: make(chan string, 1)}, t.Logf)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = conn.Serve(ctx) }()
	result := make(chan error, 1)
	var got struct{ Answer string }
	go func() { result <- conn.Request(ctx, "ask", map[string]string{"q": "?"}, &got) }()
	reader := bufio.NewReader(outR)
	line, err := reader.ReadBytes('\n')
	require.NoError(t, err)
	var req map[string]any
	require.NoError(t, json.Unmarshal(line, &req))
	require.Equal(t, "ask", req["method"])
	id, _ := json.Marshal(req["id"])
	_, err = io.WriteString(inW, `{"jsonrpc":"2.0","id":`+string(id)+`,"result":{"Answer":"yes"}}`+"\n")
	require.NoError(t, err)
	require.NoError(t, <-result)
	require.Equal(t, "yes", got.Answer)

	// The end of input abandons outstanding requests.
	go func() { result <- conn.Request(ctx, "ask", nil, nil) }()
	_, err = reader.ReadBytes('\n')
	require.NoError(t, err)
	require.NoError(t, inW.Close())
	require.ErrorIs(t, <-result, ErrClosed)
}

func TestSessionUpdateEncoding(t *testing.T) {
	text := "new"
	data, err := json.Marshal(SessionUpdate{SessionUpdate: "tool_call", ToolCall: &ToolCallFields{ToolCallID: "c1", Title: "Write a.txt", Kind: "edit", Status: "pending", Content: []ToolCallContent{{Type: "diff", Path: "/w/a.txt", NewText: &text}}}})
	require.NoError(t, err)
	require.JSONEq(t, `{"sessionUpdate":"tool_call","toolCallId":"c1","title":"Write a.txt","kind":"edit","status":"pending","content":[{"type":"diff","path":"/w/a.txt","oldText":null,"newText":"new"}]}`, string(data))
	data, err = json.Marshal(SessionUpdate{SessionUpdate: "plan"})
	require.NoError(t, err)
	require.JSONEq(t, `{"sessionUpdate":"plan","entries":[]}`, string(data))
	data, err = json.Marshal(SessionUpdate{SessionUpdate: "agent_message_chunk", Content: &ContentBlock{Type: "text", Text: "hi"}})
	require.NoError(t, err)
	require.JSONEq(t, `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}`, string(data))
}

func TestPromptInput(t *testing.T) {
	text, atts, err := promptInput([]ContentBlock{
		{Type: "text", Text: "look"},
		{Type: "resource", Resource: &EmbeddedResource{URI: "file:///tmp/a.go", Text: "package a"}},
		{Type: "image", Data: "aGk=", MimeType: "image/png"},
	})
	require.Nil(t, err)
	require.Contains(t, text, "look")
	require.Contains(t, text, "package a")
	require.Len(t, atts, 1)
	require.Equal(t, []byte("hi"), atts[0].Data)
	_, _, err = promptInput([]ContentBlock{{Type: "audio", Data: "aGk="}})
	require.NotNil(t, err)
	_, _, err = promptInput(nil)
	require.NotNil(t, err)
}

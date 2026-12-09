package stdio

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"sync/atomic"
)

// maxFrameBytes bounds one inbound line. Prompts can carry base64 images, so
// the limit is generous, but a runaway client cannot exhaust memory.
var maxFrameBytes atomic.Int64

func init() { maxFrameBytes.Store(64 << 20) }

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("json-rpc error %d: %s", e.Code, e.Message) }

// message is any JSON-RPC 2.0 frame.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// response is an outbound response; Result is always present on success.
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// Handler serves inbound requests and notifications. HandleRequest runs on
// its own goroutine; after, when non-nil, runs once the response is written
// (used to send notifications that must follow the response).
// HandleNotification runs on the read loop and must not block.
type Handler interface {
	HandleRequest(ctx context.Context, method string, params json.RawMessage) (result any, rpcErr *RPCError, after func())
	HandleNotification(ctx context.Context, method string, params json.RawMessage)
}

// Conn is a newline-delimited JSON-RPC 2.0 peer: it serves the handler and
// can issue requests and notifications to the other side.
type Conn struct {
	in      *bufio.Reader
	out     io.Writer
	handler Handler
	logf    func(format string, args ...any)

	writeMu sync.Mutex
	nextID  atomic.Int64

	pendingMu sync.Mutex
	pending   map[string]chan *message
	closed    chan struct{}
	closeOnce sync.Once
	requests  sync.WaitGroup
}

// NewConn wraps a reader/writer pair. logf receives diagnostics; it must not
// write to out.
func NewConn(in io.Reader, out io.Writer, handler Handler, logf func(string, ...any)) *Conn {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Conn{in: bufio.NewReaderSize(in, 64<<10), out: out, handler: handler, logf: logf, pending: make(map[string]chan *message), closed: make(chan struct{})}
}

// Done closes when the inbound stream has ended.
func (c *Conn) Done() <-chan struct{} { return c.closed }

// Serve reads frames until the input ends or ctx is cancelled. In-flight
// request handlers see their context cancelled when Serve returns; Serve
// waits for them to finish writing.
func (c *Conn) Serve(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		c.close()
		c.requests.Wait()
	}()
	lines := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		for {
			line, err := c.readFrame()
			if line != nil {
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				readErr <- err
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-readErr:
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		case line := <-lines:
			c.dispatch(ctx, line)
		}
	}
}

var errFrameTooLarge = errors.New("frame too large")

// readFrame returns the next non-empty line (without the newline). A line
// over maxFrameBytes is skipped and reported as a parse error frame.
func (c *Conn) readFrame() ([]byte, error) {
	for {
		var buf []byte
		tooLarge := false
		for {
			chunk, err := c.in.ReadSlice('\n')
			if !tooLarge {
				if len(buf)+len(chunk) > int(maxFrameBytes.Load()) {
					tooLarge, buf = true, nil
				} else {
					buf = append(buf, chunk...)
				}
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			if err != nil {
				if tooLarge {
					return []byte{0}, err
				}
				line := bytes.TrimSpace(buf)
				if len(line) == 0 {
					return nil, err
				}
				return line, err
			}
			break
		}
		if tooLarge {
			// A NUL byte is never valid JSON; dispatch reports a parse error.
			return []byte{0}, nil
		}
		line := bytes.TrimSpace(buf)
		if len(line) > 0 {
			return line, nil
		}
	}
}

func validID(id json.RawMessage) bool {
	if len(id) == 0 {
		return false
	}
	switch id[0] {
	case '"':
		var s string
		return json.Unmarshal(id, &s) == nil
	case 'n':
		return string(id) == "null"
	default:
		_, err := strconv.ParseFloat(string(id), 64)
		return err == nil
	}
}

func (c *Conn) dispatch(ctx context.Context, line []byte) {
	if line[0] == '[' {
		c.writeError(json.RawMessage("null"), &RPCError{Code: CodeInvalidRequest, Message: "batch requests are not supported"})
		return
	}
	var msg message
	if err := json.Unmarshal(line, &msg); err != nil {
		c.logf("acp stdio: unparseable frame: %v", err)
		c.writeError(json.RawMessage("null"), &RPCError{Code: CodeParseError, Message: "parse error: frame is not a JSON object"})
		return
	}
	hasID := len(msg.ID) > 0 && string(msg.ID) != "null"
	if hasID && !validID(msg.ID) {
		c.writeError(json.RawMessage("null"), &RPCError{Code: CodeInvalidRequest, Message: "id must be a string or number"})
		return
	}
	if msg.JSONRPC != "2.0" {
		id := msg.ID
		if !hasID {
			id = json.RawMessage("null")
		}
		if msg.Method != "" && !hasID {
			c.logf("acp stdio: dropping notification %q without jsonrpc 2.0", msg.Method)
			return
		}
		c.writeError(id, &RPCError{Code: CodeInvalidRequest, Message: `jsonrpc must be "2.0"`})
		return
	}
	switch {
	case msg.Method != "" && hasID:
		c.requests.Add(1)
		go func() {
			defer c.requests.Done()
			c.serveRequest(ctx, msg)
		}()
	case msg.Method != "":
		func() {
			defer func() {
				if r := recover(); r != nil {
					c.logf("acp stdio: notification %s panicked: %v", msg.Method, r)
				}
			}()
			c.handler.HandleNotification(ctx, msg.Method, msg.Params)
		}()
	case hasID && (msg.Result != nil || msg.Error != nil):
		c.deliver(&msg)
	default:
		id := msg.ID
		if !hasID {
			id = json.RawMessage("null")
		}
		c.writeError(id, &RPCError{Code: CodeInvalidRequest, Message: "frame is neither a request, a notification nor a response"})
	}
}

func (c *Conn) serveRequest(ctx context.Context, msg message) {
	var (
		result any
		rpcErr *RPCError
		after  func()
	)
	func() {
		defer func() {
			if r := recover(); r != nil {
				c.logf("acp stdio: %s panicked: %v", msg.Method, r)
				rpcErr = &RPCError{Code: CodeInternalError, Message: fmt.Sprintf("internal error handling %s", msg.Method)}
			}
		}()
		result, rpcErr, after = c.handler.HandleRequest(ctx, msg.Method, msg.Params)
	}()
	if rpcErr != nil {
		c.writeError(msg.ID, rpcErr)
		return
	}
	data, err := json.Marshal(result)
	if err != nil {
		c.writeError(msg.ID, &RPCError{Code: CodeInternalError, Message: "failed to encode result"})
		return
	}
	c.write(response{JSONRPC: "2.0", ID: msg.ID, Result: data})
	if after != nil {
		after()
	}
}

func (c *Conn) deliver(msg *message) {
	key := string(msg.ID)
	c.pendingMu.Lock()
	ch, ok := c.pending[key]
	delete(c.pending, key)
	c.pendingMu.Unlock()
	if !ok {
		c.logf("acp stdio: response to unknown request id %s", key)
		return
	}
	ch <- msg
}

func (c *Conn) writeError(id json.RawMessage, rpcErr *RPCError) {
	c.write(response{JSONRPC: "2.0", ID: id, Error: rpcErr})
}

// write encodes one frame and its newline in a single locked write.
func (c *Conn) write(frame any) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.out.Write(data)
	if err != nil {
		c.logf("acp stdio: write failed: %v", err)
	}
	return err
}

// Notify sends a notification to the client.
func (c *Conn) Notify(method string, params any) error {
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.write(message{JSONRPC: "2.0", Method: method, Params: data})
}

// ErrClosed reports a request abandoned because the connection ended.
var ErrClosed = errors.New("acp stdio: connection closed")

// Request sends a request to the client and waits for its response, ctx, or
// the end of the connection.
func (c *Conn) Request(ctx context.Context, method string, params any, result any) error {
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	id := json.RawMessage(strconv.FormatInt(c.nextID.Add(1), 10))
	ch := make(chan *message, 1)
	c.pendingMu.Lock()
	select {
	case <-c.closed:
		c.pendingMu.Unlock()
		return ErrClosed
	default:
	}
	c.pending[string(id)] = ch
	c.pendingMu.Unlock()
	forget := func() {
		c.pendingMu.Lock()
		delete(c.pending, string(id))
		c.pendingMu.Unlock()
	}
	if err := c.write(message{JSONRPC: "2.0", ID: id, Method: method, Params: data}); err != nil {
		forget()
		return err
	}
	select {
	case msg := <-ch:
		if msg.Error != nil {
			return msg.Error
		}
		if result != nil && len(msg.Result) > 0 {
			return json.Unmarshal(msg.Result, result)
		}
		return nil
	case <-ctx.Done():
		forget()
		return ctx.Err()
	case <-c.closed:
		forget()
		return ErrClosed
	}
}

func (c *Conn) close() {
	c.closeOnce.Do(func() { close(c.closed) })
}

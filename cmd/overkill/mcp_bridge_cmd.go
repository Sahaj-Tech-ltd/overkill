package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	"github.com/spf13/cobra"
)

// mcp-bridge relays MCP JSON-RPC lines between an agent CLI (stdio) and the
// desktop app's loopback team bridge, so the app can offer tools (start a
// worker, wait for reports, answer a worker's approval) that act on its own
// live sessions. The address and token come from the environment the app
// writes into the CLI's MCP config; only 127.0.0.1 / localhost is accepted.
var mcpBridgeCmd = &cobra.Command{
	Use:    "mcp-bridge",
	Short:  "Relay MCP over stdio to the desktop app's local team bridge",
	Hidden: true,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runMCPBridge(cmd.Context(), os.Getenv("OVERKILL_BRIDGE_URL"), os.Getenv("OVERKILL_BRIDGE_TOKEN"), os.Stdin, os.Stdout)
	},
}

func init() { rootCmd.AddCommand(mcpBridgeCmd) }

func bridgeURLAllowed(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" {
		return errors.New("OVERKILL_BRIDGE_URL must be an http:// loopback address")
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
		return nil
	}
	return errors.New("OVERKILL_BRIDGE_URL must point at this computer (127.0.0.1)")
}

func runMCPBridge(ctx context.Context, endpoint, token string, in io.Reader, out io.Writer) error {
	if endpoint == "" || token == "" {
		return errors.New("OVERKILL_BRIDGE_URL and OVERKILL_BRIDGE_TOKEN are required")
	}
	if err := bridgeURLAllowed(endpoint); err != nil {
		return err
	}
	client := &http.Client{} // calls such as wait_for_reports block for minutes
	var writeMu sync.Mutex
	var wg sync.WaitGroup
	write := func(b []byte) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_, _ = out.Write(append(bytes.TrimSpace(b), '\n'))
	}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	// Reading stdin is blocking and closing it does not reliably wake a read,
	// so the read happens on its own goroutine and the loop selects on the
	// context: SIGINT/SIGTERM (main's signal.NotifyContext) then exits the
	// process instead of leaving it parked on stdin forever.
	lines := make(chan string)
	go func() {
		defer close(lines)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line != "" {
				lines <- line
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil // asked to stop
		case line, ok := <-lines:
			if !ok {
				wg.Wait()
				return scanner.Err()
			}
			var msg struct {
				ID json.RawMessage `json:"id"`
			}
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				write([]byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"parse error"}}`))
				continue
			}
			hasID := len(msg.ID) > 0 && string(msg.ID) != "null"
			body := []byte(line)
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp, err := bridgePost(ctx, client, endpoint, token, body)
				if !hasID {
					return
				}
				if err != nil {
					e, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32603, "message": err.Error()}})
					write(e)
					return
				}
				write(resp)
			}()
		}
	}
}

func bridgePost(ctx context.Context, client *http.Client, endpoint, token string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the Overkill app is not reachable: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the Overkill app refused the call (%d): %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return data, nil
}

package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// RelayAgent hands every gateway turn to another program over HTTP instead
// of running Overkill's own agent. The Overkill desktop app uses it to answer
// Telegram, Discord and the other gateways from a Claude Code or Codex
// session on the user's own account.
//
// Protocol (all requests carry "Authorization: Bearer <token>"):
//
//	POST <base>/turn      {"session":"…","text":"…"}  → NDJSON lines
//	    {"type":"token","content":"…"} | {"type":"tool","name":"…"} |
//	    {"type":"error","content":"…"} | {"type":"done"}
//	POST <base>/interrupt {"session":"…"}
//	POST <base>/steer     {"session":"…","text":"…"}
//	POST <base>/command   {"session":"…","command":"undo|compact|…"} → {"text":"…"}
type RelayAgent struct {
	Base   string
	Token  string
	Client *http.Client
}

// NewRelayAgent validates the relay address. Only loopback addresses are
// accepted: the token travels in clear text.
func NewRelayAgent(base, token string) (*RelayAgent, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || u.Scheme != "http" {
		return nil, fmt.Errorf("relay: address must be http://127.0.0.1:<port>")
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return nil, fmt.Errorf("relay: only loopback addresses are allowed")
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("relay: token required")
	}
	return &RelayAgent{Base: u.String(), Token: token, Client: &http.Client{}}, nil
}

// AgentForSession binds a per-chat view; the dispatcher serializes turns per session.
func (r *RelayAgent) AgentForSession(_ context.Context, sessionID string) (AgentSender, error) {
	return &relaySession{relay: r, id: sessionID}, nil
}

func (r *RelayAgent) post(ctx context.Context, path string, body any) (*http.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.Base+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.Token)
	resp, err := r.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("relay unreachable: is the Overkill desktop app open?")
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		var problem struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&problem)
		if problem.Error == "" {
			problem.Error = resp.Status
		}
		return nil, errors.New(problem.Error)
	}
	return resp, nil
}

func (r *RelayAgent) simple(ctx context.Context, path string, body any) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	resp, err := r.post(ctx, path, body)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		Text string `json:"text"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out.Text, nil
}

// The legacy single-agent surface is never used once AgentForSession exists,
// but RelayAgent must still satisfy AgentSender for the dispatcher.
type relaySession struct {
	relay *RelayAgent
	id    string
}

var errRelayUnsupported = errors.New("not available when replies come from the desktop app's Claude Code or Codex session")

func (r *RelayAgent) Stream(ctx context.Context, in string) (<-chan agent.StreamEvent, error) {
	return (&relaySession{relay: r, id: "default"}).Stream(ctx, in)
}
func (r *RelayAgent) SetSessionID(string)                     {}
func (r *RelayAgent) SessionID() string                       { return "" }
func (r *RelayAgent) EStop()                                  {}
func (r *RelayAgent) Interrupt()                              {}
func (r *RelayAgent) SetQuestionFunc(agent.QuestionFunc)      {}
func (r *RelayAgent) Undo() (string, error)                   { return "", errRelayUnsupported }
func (r *RelayAgent) Retry(context.Context) (string, error)   { return "", errRelayUnsupported }
func (r *RelayAgent) Steer(string) string                     { return errRelayUnsupported.Error() }
func (r *RelayAgent) Fork(string) (string, error)             { return "", errRelayUnsupported }
func (r *RelayAgent) Snapshot(string) (string, error)         { return "", errRelayUnsupported }
func (r *RelayAgent) Rollback(int) (string, error)            { return "", errRelayUnsupported }
func (r *RelayAgent) Snapshots() (string, error)              { return "", errRelayUnsupported }
func (r *RelayAgent) SetGoal(context.Context, string) error   { return errRelayUnsupported }
func (r *RelayAgent) GetGoal(context.Context) (string, error) { return "", nil }
func (r *RelayAgent) PauseGoal(context.Context) error         { return errRelayUnsupported }
func (r *RelayAgent) ResumeGoal(context.Context) error        { return errRelayUnsupported }
func (r *RelayAgent) ClearGoal(context.Context) error         { return errRelayUnsupported }
func (r *RelayAgent) Compact(context.Context) (*agent.CompactResult, error) {
	return nil, errRelayUnsupported
}
func (r *RelayAgent) ExportHistory(string) (string, error) { return "", errRelayUnsupported }
func (r *RelayAgent) SetThinkingLevel(string)              {}
func (r *RelayAgent) ThinkingLevel() string                { return "" }
func (r *RelayAgent) Mode() string                         { return "build" }
func (r *RelayAgent) IsBusy() bool                         { return false }

type relayLine struct {
	Type    string `json:"type"`
	Content string `json:"content"`
	Name    string `json:"name"`
}

func (s *relaySession) Stream(ctx context.Context, in string) (<-chan agent.StreamEvent, error) {
	resp, err := s.relay.post(ctx, "/turn", map[string]string{"session": s.id, "text": in})
	if err != nil {
		return nil, err
	}
	out := make(chan agent.StreamEvent, 32)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		send := func(ev agent.StreamEvent) bool {
			select {
			case out <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
		for scanner.Scan() {
			var line relayLine
			if json.Unmarshal(scanner.Bytes(), &line) != nil {
				continue
			}
			switch line.Type {
			case "token":
				if !send(agent.StreamEvent{Type: agent.EventToken, Content: line.Content}) {
					return
				}
			case "tool":
				if !send(agent.StreamEvent{Type: agent.EventToolStart, ToolName: line.Name, ToolCall: &providers.ToolCall{Name: line.Name}}) {
					return
				}
			case "error":
				msg := line.Content
				if msg == "" {
					msg = "the session reported an error"
				}
				send(agent.StreamEvent{Type: agent.EventError, Error: errors.New(msg), Content: msg})
				return
			case "done":
				send(agent.StreamEvent{Type: agent.EventDone})
				return
			}
		}
		if err := scanner.Err(); err != nil && ctx.Err() == nil {
			send(agent.StreamEvent{Type: agent.EventError, Error: fmt.Errorf("relay stream: %w", err)})
		}
	}()
	return out, nil
}

func (s *relaySession) command(name string) (string, error) {
	return s.relay.simple(context.Background(), "/command", map[string]string{"session": s.id, "command": name})
}

func (s *relaySession) SetSessionID(string)                {}
func (s *relaySession) SessionID() string                  { return s.id }
func (s *relaySession) EStop()                             { s.Interrupt() }
func (s *relaySession) SetQuestionFunc(agent.QuestionFunc) {}
func (s *relaySession) Interrupt() {
	_, _ = s.relay.simple(context.Background(), "/interrupt", map[string]string{"session": s.id})
}
func (s *relaySession) Undo() (string, error)                 { return s.command("undo") }
func (s *relaySession) Retry(context.Context) (string, error) { return "", errRelayUnsupported }
func (s *relaySession) Steer(msg string) string {
	text, err := s.relay.simple(context.Background(), "/steer", map[string]string{"session": s.id, "text": msg})
	if err != nil {
		return err.Error()
	}
	return text
}
func (s *relaySession) Fork(string) (string, error)             { return "", errRelayUnsupported }
func (s *relaySession) Snapshot(string) (string, error)         { return "", errRelayUnsupported }
func (s *relaySession) Rollback(int) (string, error)            { return "", errRelayUnsupported }
func (s *relaySession) Snapshots() (string, error)              { return "", errRelayUnsupported }
func (s *relaySession) SetGoal(context.Context, string) error   { return errRelayUnsupported }
func (s *relaySession) GetGoal(context.Context) (string, error) { return "", nil }
func (s *relaySession) PauseGoal(context.Context) error         { return errRelayUnsupported }
func (s *relaySession) ResumeGoal(context.Context) error        { return errRelayUnsupported }
func (s *relaySession) ClearGoal(context.Context) error         { return errRelayUnsupported }
func (s *relaySession) Compact(context.Context) (*agent.CompactResult, error) {
	text, err := s.command("compact")
	if err != nil {
		return nil, err
	}
	return &agent.CompactResult{Summary: text}, nil
}
func (s *relaySession) ExportHistory(string) (string, error) { return "", errRelayUnsupported }
func (s *relaySession) SetThinkingLevel(string)              {}
func (s *relaySession) ThinkingLevel() string                { return "" }
func (s *relaySession) Mode() string                         { return "build" }
func (s *relaySession) IsBusy() bool                         { return false }

var (
	_ AgentSender          = (*RelayAgent)(nil)
	_ SessionAgentProvider = (*RelayAgent)(nil)
	_ AgentSender          = (*relaySession)(nil)
)

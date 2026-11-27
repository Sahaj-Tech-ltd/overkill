package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/cost"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newProfileTestServer(t *testing.T, userYAML string) (*Server, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("OVERKILL_HOME", home)
	if userYAML != "" {
		require.NoError(t, os.WriteFile(filepath.Join(home, "user.yaml"), []byte(userYAML), 0o600))
	}
	cfg := config.Default()
	cfg.Agent.DefaultProvider = "fixture"
	cfg.Agent.DefaultModel = "gpt-4o-mini"
	cfg.Providers = []config.ProviderConfig{{Name: "fixture", Type: "openai", APIKey: "fixture-only", BaseURL: "http://127.0.0.1:1"}}
	metadata := session.NewSession(t.TempDir())
	store := &mockSessionStore{sessions: map[string]*session.Session{metadata.ID: metadata}}
	s := NewServer(ServerConfig{Config: cfg, SessionStore: store, SessionRuntimeFactory: func(_ context.Context, sess *session.Session) (*SessionRuntime, error) {
		registry := tools.NewRegistry()
		require.NoError(t, registry.Register(tools.NewFSTool(sess.Folder)))
		return &SessionRuntime{Tools: registry}, nil
	}})
	t.Cleanup(func() { s.Close() })
	return s, metadata.ID
}

func TestCreateAgentAppliesUserYAMLSafetyProfile(t *testing.T) {
	cases := []struct {
		name, yaml string
		check      func(t *testing.T, a *agent.Agent)
	}{
		{"missing file", "", func(t *testing.T, a *agent.Agent) {
			require.True(t, a.SafetyPolicy().IsZero())
		}},
		{"no profile", "schema_version: 1\nbasic:\n  confirm_writes: true\n", func(t *testing.T, a *agent.Agent) {
			require.True(t, a.SafetyPolicy().IsZero(), "fields without a profile keep current behaviour")
		}},
		{"yolo (desktop default)", "schema_version: 1\nprofile: yolo\n", func(t *testing.T, a *agent.Agent) {
			require.True(t, a.SafetyPolicy().IsZero(), "yolo adds nothing on top of the approval level")
		}},
		{"remote", "schema_version: 1\nprofile: remote\n", func(t *testing.T, a *agent.Agent) {
			p := a.SafetyPolicy()
			require.Equal(t, "remote", p.Profile)
			require.Equal(t, []string{"pty_shell"}, p.DeniedTools)
			require.True(t, a.PolicyRequiresApproval("shell", `{"command":"ls"}`, "high"))
			require.True(t, a.PolicyRequiresApproval("fs", `{"action":"write"}`, "medium"))
		}},
		{"explicit field wins", "schema_version: 1\nprofile: default\nbasic:\n  confirm_writes: false\n", func(t *testing.T, a *agent.Agent) {
			p := a.SafetyPolicy()
			require.False(t, p.ConfirmWrites)
			require.True(t, p.ConfirmDangerous)
			require.False(t, a.PolicyRequiresApproval("fs", `{"action":"write"}`, "medium"))
			require.True(t, a.PolicyRequiresApproval("shell", `{"command":"rm -rf build"}`, "high"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, id := newProfileTestServer(t, tc.yaml)
			a, rpcErr := s.getOrCreateAgent(t.Context(), id)
			require.Nil(t, rpcErr)
			tc.check(t, a)
		})
	}
}

func TestCreateAgentRefusesUnreadableSafetyProfile(t *testing.T) {
	s, id := newProfileTestServer(t, "schema_version: 1\nprofile: reckless\n")
	_, rpcErr := s.getOrCreateAgent(t.Context(), id)
	require.NotNil(t, rpcErr)
	assert.Contains(t, rpcErr.Message, "safety profile")
}

// writeTool records whether it ran.
type writeTool struct{ ran chan struct{} }

func (w writeTool) Name() string { return "fs_write" }
func (w writeTool) Execute(context.Context, json.RawMessage) (json.RawMessage, error) {
	close(w.ran)
	return json.RawMessage(`{"ok":true}`), nil
}

// At the default (supervised) level the desktop's approval func auto-allows;
// a profile that requires approval makes it ask through the chat instead.
func TestApprovalFuncAsksWhenSafetyProfileRequires(t *testing.T) {
	for _, withPolicy := range []bool{false, true} {
		t.Run(map[bool]string{false: "no profile", true: "confirm_writes"}[withPolicy], func(t *testing.T) {
			s, ts := newTestServer(t)
			calls := 0
			p := providers.NewMockProvider("mock", nil, func(providers.Request) (providers.Response, error) {
				calls++
				if calls == 1 {
					return providers.Response{ToolCalls: []providers.ToolCall{{ID: "c1", Name: "fs_write", Arguments: `{"path":"a.go","content":"x"}`}}}, nil
				}
				return providers.Response{Content: "done"}, nil
			})
			reg := tools.NewRegistry()
			tool := writeTool{ran: make(chan struct{})}
			require.NoError(t, reg.Register(tool))
			a := agent.New(agent.Config{Provider: p, Tools: reg, Tokenizer: tokenizer.NewEstimator(), Model: "m", MaxTokens: 4096, SessionID: "s1"})
			t.Cleanup(a.Shutdown)
			s.wireApprovalFunc(a, "s1")
			if withPolicy {
				a.SetSafetyPolicy(agent.SafetyPolicy{Profile: "default", ConfirmWrites: true})
			}

			done := make(chan error, 1)
			go func() { _, err := a.Run(context.Background(), "write a.go"); done <- err }()
			if withPolicy {
				var questionID, prompt string
				require.Eventually(t, func() bool {
					s.mu.RLock()
					defer s.mu.RUnlock()
					questionID = s.pendingQuestionIDs["s1"]
					if q := s.pendingQuestionData["s1"]; q != nil {
						prompt = q.Prompt
					}
					return questionID != ""
				}, 5*time.Second, 10*time.Millisecond)
				assert.True(t, strings.HasPrefix(prompt, "Allow fs_write?"), prompt)
				r := readRPCResponse(t, doRPC(t, ts, "agent.answer", map[string]any{"session_id": "s1", "question_id": questionID, "index": 2}))
				require.Nil(t, r.Error)
			}
			require.NoError(t, <-done)
			select {
			case <-tool.ran:
				assert.False(t, withPolicy, "a denied write must not run")
			default:
				assert.True(t, withPolicy, "without a profile supervised runs the write without asking")
			}
		})
	}
}

func TestTurnCostLedgerEnforcesMonthlyCap(t *testing.T) {
	s, _ := newTestServer(t)
	tracker := &fakeCostTracker{}
	prov := pricedProvider()
	model := "priced-model"
	ledger := &turnCostLedger{s: s, tracker: tracker, sessionID: "s1", provider: "mock", prov: prov, model: func() string { return model },
		monthlyCapUSD: 50, capProfile: "paranoid", now: func() time.Time { return time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC) }}

	require.NoError(t, ledger.Check(context.Background()))
	require.NoError(t, tracker.Record(context.Background(), cost.Entry{SessionID: "other", CostUSD: 49}))
	require.NoError(t, ledger.Check(context.Background()))
	require.NoError(t, tracker.Record(context.Background(), cost.Entry{SessionID: "other", CostUSD: 1}))
	err := ledger.Check(context.Background())
	require.ErrorIs(t, err, cost.ErrBudgetExceeded)
	assert.Contains(t, err.Error(), "monthly cap")
	assert.Contains(t, err.Error(), "paranoid")

	// Tracker failures fail closed; unpriced models cannot be held to the cap.
	tracker.failErr = errors.New("db down")
	require.Error(t, ledger.Check(context.Background()))
	tracker.failErr = nil
	model = "mystery-model"
	err = ledger.Check(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no pricing")

	// No cap and no configured limits: never queries the tracker.
	ledger.monthlyCapUSD = 0
	tracker.failErr = errors.New("db down")
	require.NoError(t, ledger.Check(context.Background()))
}

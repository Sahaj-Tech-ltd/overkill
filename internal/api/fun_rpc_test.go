package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/features"
	"github.com/Sahaj-Tech-ltd/overkill/internal/personality"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/stretchr/testify/require"
)

// funRPC sends one JSON-RPC request through the real /rpc handler.
func funRPC(t *testing.T, s *Server, method string, params interface{}) map[string]interface{} {
	t.Helper()
	body := map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		body["params"] = params
	}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	s.handleRPC(rec, httptest.NewRequest(http.MethodPost, "/rpc", bytes.NewReader(raw)))
	var resp struct {
		Result map[string]interface{} `json:"result"`
		Error  *RPCError              `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Nil(t, resp.Error, "rpc error: %+v", resp.Error)
	return resp.Result
}

func funServer(level string) *Server {
	cfg := config.Default()
	cfg.Personality.Level = level
	return &Server{cfg: cfg, agents: map[string]*agent.Agent{}}
}

func TestFunFactRPC(t *testing.T) {
	s := funServer("subtle")
	got := funRPC(t, s, "fun.fact", map[string]string{"category": "debug"})
	require.Equal(t, "debug", got["category"])
	require.NotEmpty(t, got["fact"])

	// Without a category the local hour picks it.
	s.mu.RLock()
	rt := s.funRT()
	s.mu.RUnlock()
	rt.clock = func() time.Time { return time.Date(2026, 11, 27, 3, 0, 0, 0, time.Local) }
	got = funRPC(t, s, "fun.fact", nil)
	require.Equal(t, "sleep", got["category"])
	require.NotEmpty(t, got["fact"])

	// An unknown category falls back to a real fact with its own category.
	got = funRPC(t, s, "fun.fact", map[string]string{"category": "no-such-category"})
	require.NotEqual(t, "no-such-category", got["category"])
	require.NotEmpty(t, got["fact"])
}

func TestFunQuoteRPC(t *testing.T) {
	off := funServer("off")
	require.Equal(t, map[string]interface{}{"available": false}, funRPC(t, off, "fun.quote", map[string]string{"situation": "debug"}))

	s := funServer("witty")
	got := funRPC(t, s, "fun.quote", map[string]string{"situation": "debug"})
	require.Equal(t, "debugging", got["category"])
	require.NotEmpty(t, got["line"])
	require.NotEmpty(t, got["film"])
	require.NotContains(t, got["film"], "(19")
	if year, ok := got["year"]; ok {
		require.Greater(t, year.(float64), 1900.0)
	}
	// Repeat avoidance: the same line never comes back twice in a row.
	last := got["line"]
	for i := 0; i < 20; i++ {
		next := funRPC(t, s, "fun.quote", map[string]string{"situation": "debug"})
		require.NotEqual(t, last, next["line"])
		last = next["line"]
	}
	// No situation: any category.
	got = funRPC(t, s, "fun.quote", nil)
	require.NotEmpty(t, got["line"])
	require.NotEmpty(t, got["category"])
}

func TestPersonalityStatusRPC(t *testing.T) {
	home := t.TempDir()
	s := funServer("witty")
	s.cfg.Personality.Language = "ja"
	s.cfg.Agent.DefaultModel = "claude-sonnet-4-5"
	s.ConfigureExclusives(ExclusivesHost{Home: home})

	got := funRPC(t, s, "personality.status", nil)
	require.Equal(t, "witty", got["level"])
	require.Equal(t, "ja", got["language"])
	require.Equal(t, map[string]interface{}{"active": false, "count": 0.0}, got["cooking"])
	require.Equal(t, []interface{}{}, got["milestones"])
	require.Contains(t, got["fingerprint"].(map[string]interface{})["family"], "claude")
	require.Nil(t, got["style"])

	s.mu.RLock()
	rt := s.funRT()
	s.mu.RUnlock()
	rt.clock = func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.Local) }
	// First message: cold start infers the profile; "let him cook" fires cooking mode.
	rt.observe("sess-1", "hey, let him cook. I need the flaky postgres migration test fixed asap today")
	funBeatRecorder{rt: rt}.RecordBeat(agent.BeatFirstSuccess, "", "sess-1")
	funBeatRecorder{rt: rt}.RecordBeat(agent.BeatFirstSuccess, "again", "sess-1")

	got = funRPC(t, s, "personality.status", nil)
	require.Equal(t, 1.0, got["cooking"].(map[string]interface{})["count"])
	milestones := got["milestones"].([]interface{})
	require.Len(t, milestones, 1, "first-of-kind only")
	m := milestones[0].(map[string]interface{})
	require.Equal(t, "first_success", m["kind"])
	_, err := time.Parse(time.RFC3339, m["at"].(string))
	require.NoError(t, err)
	style := got["style"].(map[string]interface{})
	require.Equal(t, "high", style["urgency"])
	require.Equal(t, "casual", style["formality"])
	require.NotEmpty(t, style["verbosity"])
	require.NotEmpty(t, style["depth"])
	require.FileExists(t, filepath.Join(home, "memories", "relationship.json"))
	require.FileExists(t, filepath.Join(home, "memories", "relationship-arc.json"))

	// The fingerprint the recalibration probe saved wins over the default model.
	tracker := personality.NewFingerprintTracker()
	tracker.Update(tracker.Detect("gpt-4o"))
	require.NoError(t, tracker.SaveToFile(filepath.Join(home, "memories", "model_fingerprint.json")))
	got = funRPC(t, s, "personality.status", nil)
	require.Contains(t, got["fingerprint"].(map[string]interface{})["family"], "gpt")
	require.NotZero(t, got["fingerprint"].(map[string]interface{})["context_window"])

	// Milestones survive a restart.
	again := funServer("witty")
	again.ConfigureExclusives(ExclusivesHost{Home: home})
	require.Len(t, funRPC(t, again, "personality.status", nil)["milestones"], 1)
}

func TestFunTurnDirectives(t *testing.T) {
	rt := newFunRuntime(personality.LevelWitty)
	rt.observe("a", "ok let him cook")
	block := rt.directives("a", nil)
	require.Contains(t, block, "Cooking mode")
	require.NotContains(t, rt.directives("b", nil), "Cooking mode", "directives are per session")
	// A duplicate delivery of the same message does not re-trigger.
	rt.observe("a", "ok let him cook")
	count, _ := rt.cooking.CookingStats()
	require.Equal(t, 1, count)
	// The next message replaces the turn's directives.
	rt.observe("a", "now write the docs")
	require.NotContains(t, rt.directives("a", nil), "Cooking mode")

	// Shouting trips frustration mirroring.
	rt.observe("a", "NO. STOP. I SAID PUSH IT")
	rt.observe("a", "WHY ARE YOU STILL TALKING. JUST DO IT")
	require.Contains(t, rt.directives("a", nil), "frustrated")

	// Level off: nothing is injected.
	quiet := newFunRuntime(personality.LevelOff)
	quiet.observe("a", "ok let him cook")
	require.Empty(t, quiet.directives("a", nil))

	// Prompt flags: a flag's "prompt" tag joins the prompt while enabled.
	fm := features.NewManager()
	fm.Register(&features.Flag{Name: "terse_tests", Default: true, Tags: map[string]string{"prompt": "PROMPT-FLAG: keep test names short."}})
	fm.Register(&features.Flag{Name: "dormant", Default: false, Tags: map[string]string{"prompt": "PROMPT-FLAG: never shown."}})
	block = quiet.directives("a", fm)
	require.Contains(t, block, "keep test names short")
	require.NotContains(t, block, "never shown")
}

// TestCreateAgentWiresPersonalityRuntime drives a real session agent: the
// chat message reaches the detectors, the cooking directive reaches the
// provider's system prompt, the success milestone is recorded and the drift
// baseline is written.
func TestCreateAgentWiresPersonalityRuntime(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OVERKILL_HOME", home)
	for _, level := range []string{"witty", "off"} {
		t.Run(level, func(t *testing.T) {
			prompts := make(chan string, 4)
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Messages []struct{ Role, Content string } `json:"messages"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				prompt := ""
				for _, m := range req.Messages {
					if m.Role == "system" {
						prompt += m.Content
					}
				}
				select {
				case prompts <- prompt:
				default:
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": "Heard. Done."}, "finish_reason": "stop"}}})
			}))
			defer provider.Close()
			cfg := rewriterConfig(0, provider.URL)
			cfg.Personality.Level = level
			store := &mockSessionStore{sessions: make(map[string]*session.Session)}
			metadata := session.NewSession(t.TempDir())
			require.NoError(t, store.Create(t.Context(), metadata))
			s := &Server{cfg: cfg, sessionStore: store, toolRegistry: tools.NewRegistry(), agents: map[string]*agent.Agent{}}
			s.ConfigureExclusives(ExclusivesHost{Home: home})
			a, err := s.createAgent(t.Context(), metadata.ID)
			require.NoError(t, err)
			defer a.Shutdown()

			s.observeTurnInput(metadata.ID, "ok let him cook: fix the login test")
			_, err = a.Run(t.Context(), "ok let him cook: fix the login test")
			require.NoError(t, err)
			prompt := <-prompts
			if level == "off" {
				require.NotContains(t, prompt, "Cooking mode")
				return
			}
			require.Contains(t, prompt, "Cooking mode")

			status := funRPC(t, s, "personality.status", nil)
			kinds := []string{}
			for _, m := range status["milestones"].([]interface{}) {
				kinds = append(kinds, m.(map[string]interface{})["kind"].(string))
			}
			require.Contains(t, kinds, "first_success")
			require.Eventually(t, func() bool {
				_, err := os.Stat(filepath.Join(home, "drift", "baseline.json"))
				return err == nil
			}, 5*time.Second, 50*time.Millisecond)
		})
	}
}

func TestFunRPCRejectsBadParams(t *testing.T) {
	s := funServer("witty")
	raw := []byte(`{"jsonrpc":"2.0","id":1,"method":"fun.fact","params":{"category":7}}`)
	rec := httptest.NewRecorder()
	s.handleRPC(rec, httptest.NewRequest(http.MethodPost, "/rpc", bytes.NewReader(raw)))
	require.True(t, strings.Contains(rec.Body.String(), fmt.Sprint(InvalidParams)), rec.Body.String())
}

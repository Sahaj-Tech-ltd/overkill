package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestOneShotPrompt(t *testing.T) {
	require.Equal(t, "", oneShotPrompt(nil))
	require.Equal(t, "", oneShotPrompt([]string{"  "}))
	require.Equal(t, "summarise yesterday's commits", oneShotPrompt([]string{"summarise", "yesterday's", "commits"}))
	require.Equal(t, "one quoted arg", oneShotPrompt([]string{" one quoted arg "}))
}

func TestCLIRunOneShotHelper(t *testing.T) {
	if os.Getenv("OVERKILL_RUN_ONESHOT_HELPER") != "1" {
		return
	}
	cfg = config.Default()
	cfg.DatabaseURL = ""
	cfg.Rewriter.Enabled = false
	cfg.Agent.MaxTurns = 1
	cfg.Agent.DefaultProvider = "fixture"
	cfg.Agent.DefaultModel = "fixture"
	cfg.Providers = []config.ProviderConfig{{Name: "fixture", Type: "openai", APIKey: "test-only", BaseURL: os.Getenv("OVERKILL_RUN_ONESHOT_FIXTURE"), Models: []config.ModelConfig{{ID: "fixture", MaxTokens: 200000, MaxOutputTokens: 4096}}}}
	noPersonality = true
	command := &cobra.Command{}
	command.SetContext(context.Background())
	require.NoError(t, runAgent(command, []string{"please", "summarise", "the", "plan"}))
}

// `overkill run "prompt"` must send the prompt and exit without reading stdin.
func TestCLIRunPositionalPromptReachesProvider(t *testing.T) {
	var calls atomic.Int32
	var sawPrompt atomic.Bool
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var input struct {
			Messages []struct{ Role, Content string } `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&input)
		for _, m := range input.Messages {
			if m.Role == "user" && strings.Contains(m.Content, "please summarise the plan") {
				sawPrompt.Store(true)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"fixture","choices":[{"message":{"role":"assistant","content":"oneshot-answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
	}))
	defer fixture.Close()
	command := exec.Command(os.Args[0], "-test.run=^TestCLIRunOneShotHelper$")
	command.Dir = t.TempDir()
	command.Env = append(os.Environ(), "OVERKILL_RUN_ONESHOT_HELPER=1", "OVERKILL_RUN_ONESHOT_FIXTURE="+fixture.URL, "OVERKILL_HOME="+t.TempDir(), "DATABASE_URL=", "OVERKILL_NO_HALLUSCAN=1")
	// Stdin would only be read in interactive mode; this must never run.
	command.Stdin = strings.NewReader("this line must not be sent\n")
	output, err := command.CombinedOutput()
	require.NoError(t, err, string(output))
	require.GreaterOrEqual(t, calls.Load(), int32(1), string(output))
	require.True(t, sawPrompt.Load(), string(output))
	require.Contains(t, string(output), "oneshot-answer")
	require.NotContains(t, string(output), "Type a message")
}

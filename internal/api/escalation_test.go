package api

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

const blockedDeploy = `{"command":"make deploy-prod"}`

// escalationChat builds a chat agent the way createAgent does: a command
// scanner holding a per-chat PermissionManager, then wirePermissionSafety.
func escalationChat(t *testing.T, s *Server, sessionID string) *agent.Agent {
	t.Helper()
	p := providers.NewMockProvider("mock", nil, func(providers.Request) (providers.Response, error) {
		return providers.Response{Content: "ok"}, nil
	})
	a := agent.New(agent.Config{
		Provider: p, Tools: tools.NewRegistry(), Tokenizer: tokenizer.NewEstimator(), Model: "m", MaxTokens: 1024, SessionID: sessionID,
		Scanners: []security.Scanner{security.NewCommandScanner(
			security.WithProjectPath(t.TempDir()),
			security.WithPermissionManager(security.NewPermissionManager()),
			security.WithExtraDenyPatterns([]string{`deploy-prod`}),
		)},
	})
	t.Cleanup(a.Shutdown)
	s.wirePermissionSafety(a, sessionID)
	return a
}

type scanOutcome struct {
	blocked bool
	reason  string
}

func scanAsync(a *agent.Agent) chan scanOutcome {
	out := make(chan scanOutcome, 1)
	go func() {
		b, r := a.PreToolScanForTest("shell", blockedDeploy)
		out <- scanOutcome{b, r}
	}()
	return out
}

// A blocked command is offered through the chat's approval dialog;
// "Allow for the rest of this chat" lifts it for later identical calls
// without asking again, and the decision lands in the ledger.
func TestEscalation_AsksThroughApprovalDialog(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	s := &Server{}
	a := escalationChat(t, s, "chat")

	got := scanAsync(a)
	q := pendingClarification(t, s, "chat")
	assert.Contains(t, q["question"], "command check blocked shell")
	assert.Contains(t, q["question"], "make deploy-prod")
	require.Equal(t, escalationChoices, q["choices"])
	require.Nil(t, answerClarification(s, "chat", q["question_id"].(string), "", 1, false))
	res := <-got
	require.False(t, res.blocked, "allowed for this chat but still blocked: %s", res.reason)

	// The chat-wide grant holds: no second question.
	select {
	case res = <-scanAsync(a):
		require.False(t, res.blocked, "second call blocked: %s", res.reason)
	case <-time.After(2 * time.Second):
		t.Fatal("the second call asked again after Allow for the rest of this chat")
	}

	log := a.PermissionLog()
	require.Len(t, log, 1)
	assert.Equal(t, "allow_session", log[0].Decision)
	assert.Equal(t, agent.EscalationBlockedCommand, log[0].Kind)
}

// Deny (and an unanswered/cancelled prompt) keeps the block.
func TestEscalation_DenyAndCancelKeepBlock(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	s := &Server{}
	a := escalationChat(t, s, "chat2")

	got := scanAsync(a)
	q := pendingClarification(t, s, "chat2")
	require.Nil(t, answerClarification(s, "chat2", q["question_id"].(string), "", 2, false))
	require.True(t, (<-got).blocked, "Deny must keep the block")

	got = scanAsync(a)
	q = pendingClarification(t, s, "chat2")
	require.Nil(t, answerClarification(s, "chat2", q["question_id"].(string), "", -1, true))
	require.True(t, (<-got).blocked, "a cancelled prompt must keep the block")

	log := a.PermissionLog()
	require.Len(t, log, 2)
	assert.Equal(t, "deny", log[0].Decision)
	assert.Equal(t, "deny", log[1].Decision)
}

// [security] ask_to_override_blocks = false keeps scanner blocks final, and
// privilege_mode = "reader" starts chats read-only.
func TestEscalation_ConfigKeys(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	cfg := config.Default()
	cfg.Security.AskToOverrideBlocks = false
	cfg.Security.PrivilegeMode = "reader"
	s := &Server{cfg: cfg}
	a := escalationChat(t, s, "chat3")
	assert.Equal(t, security.ModeReader, a.PrivilegeMode())
	select {
	case res := <-scanAsync(a):
		require.True(t, res.blocked, "with ask_to_override_blocks = false the block is final")
	case <-time.After(2 * time.Second):
		t.Fatal("asked although ask_to_override_blocks = false")
	}

	assert.True(t, config.Default().Security.AskToOverrideBlocks, "escalation is on by default")
	assert.Equal(t, "writer", config.Default().Security.PrivilegeMode)
}

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdvisoryEventDescribesKnownKinds(t *testing.T) {
	evt, ok := advisoryEvent(agent.BusEvent{Kind: "tool_call_blocked", Payload: map[string]any{"tool": "bash", "reason": "rm -rf /"}})
	require.True(t, ok)
	assert.Equal(t, agent.EventAdvisory, evt.Type)
	assert.Equal(t, "Blocked bash: rm -rf /", evt.Content)
	assert.Equal(t, "advisory", streamEventType(evt))
	data := buildSSEData(evt)
	assert.Equal(t, "tool_call_blocked", data["kind"])

	evt, ok = advisoryEvent(agent.BusEvent{Kind: "budget_warning", Payload: map[string]any{"utilization": 0.83}})
	require.True(t, ok)
	assert.Equal(t, "Context budget 83% used", evt.Content)

	evt, ok = advisoryEvent(agent.BusEvent{Kind: "red_team_recommended", Payload: map[string]any{"reason": "touches auth"}})
	require.True(t, ok)
	assert.Equal(t, "red_team_recommended", streamEventType(evt), "desktop renders this kind by name")
	assert.Equal(t, "touches auth", evt.Content)

	_, ok = advisoryEvent(agent.BusEvent{Kind: "thinking"})
	assert.False(t, ok, "high-frequency internal events are not streamed")
	_, ok = advisoryEvent(agent.BusEvent{Kind: "after_turn"})
	assert.False(t, ok)
}

func TestMergeAgentAdvisoriesForwardsBusEventsDuringTurn(t *testing.T) {
	a := agent.New(agent.Config{SessionID: "s", Tools: tools.NewRegistry(), Model: "fixture"})
	events := make(chan agent.StreamEvent)
	merged := mergeAgentAdvisories(context.Background(), a, events)

	go func() {
		events <- agent.StreamEvent{Type: agent.EventToken, Content: "hi"}
		// Give the merge goroutine a chance to subscribe-and-read in order.
		time.Sleep(20 * time.Millisecond)
		a.Bus().Emit("tool_call_blocked", map[string]any{"tool": "bash", "reason": "dangerous"})
		a.Bus().Emit("thinking", map[string]any{})
		time.Sleep(20 * time.Millisecond)
		events <- agent.StreamEvent{Type: agent.EventDone}
		close(events)
	}()

	var got []agent.StreamEvent
	for evt := range merged {
		got = append(got, evt)
	}
	require.Len(t, got, 3)
	assert.Equal(t, agent.EventToken, got[0].Type)
	assert.Equal(t, agent.EventAdvisory, got[1].Type)
	assert.Equal(t, "tool_call_blocked", got[1].Phase)
	assert.Equal(t, agent.EventDone, got[2].Type)
}

func TestConsumeStreamWritesAdvisorySSE(t *testing.T) {
	rec := httptest.NewRecorder()
	events := make(chan agent.StreamEvent, 3)
	events <- agent.StreamEvent{Type: agent.EventAdvisory, Phase: "auto_compacted", Content: "Conversation compacted: 9000 -> 3000 tokens"}
	events <- agent.StreamEvent{Type: agent.EventAdvisory, Phase: "speculation_ready", Content: "Run the tests"}
	events <- agent.StreamEvent{Type: agent.EventDone}
	close(events)
	(&Server{}).consumeStreamEvents(context.Background(), rec, rec, events, nil)
	body := rec.Body.String()
	assert.Contains(t, body, "event: advisory\n")
	assert.Contains(t, body, "event: speculation_ready\n")
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, "auto_compacted") {
			var data map[string]any
			require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &data))
			assert.Equal(t, "auto_compacted", data["kind"])
			assert.Equal(t, "Conversation compacted: 9000 -> 3000 tokens", data["content"])
		}
	}
	assert.True(t, strings.HasSuffix(strings.TrimSpace(body), "}"), "done is written last")
	assert.Less(t, strings.Index(body, "event: advisory"), strings.Index(body, "event: done"))
}

func TestMergeAgentAdvisoriesFlushesBeforeTerminalAndStopsAfterError(t *testing.T) {
	a := agent.New(agent.Config{SessionID: "s", Tools: tools.NewRegistry(), Model: "fixture"})
	events := make(chan agent.StreamEvent)
	merged := mergeAgentAdvisories(context.Background(), a, events)

	go func() {
		events <- agent.StreamEvent{Type: agent.EventToken, Content: "hi"}
		// Queued on the bus right before the terminal event: must go first.
		a.Bus().Emit("budget_warning", map[string]any{"utilization": 0.9})
		events <- agent.StreamEvent{Type: agent.EventError}
		// After the error nothing else from the bus may follow.
		a.Bus().Emit("tool_call_blocked", map[string]any{"tool": "bash", "reason": "late"})
		time.Sleep(30 * time.Millisecond)
		close(events)
	}()

	var got []agent.StreamEvent
	for evt := range merged {
		got = append(got, evt)
	}
	require.Len(t, got, 3)
	assert.Equal(t, agent.EventToken, got[0].Type)
	assert.Equal(t, agent.EventAdvisory, got[1].Type)
	assert.Equal(t, "budget_warning", got[1].Phase)
	assert.Equal(t, agent.EventError, got[2].Type)
}

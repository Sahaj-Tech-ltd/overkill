package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
)

// Agent bus events a streaming client can show while a turn runs. The agent
// publishes these on its bus (agent.emit), which only the routine forwarder
// used to read, so the desktop advisory chips (desktop/src/chat-tools.js
// advisoryText) and the TUI never saw them.
//
// streamedAdvisoryKinds keep their own SSE event name; every other kind in
// advisoryDescribers is sent as SSE "advisory" with data.kind set.
var streamedAdvisoryKinds = map[agent.EventKind]bool{
	"red_team_recommended": true,
	"reflexion":            true,
	"speculation_ready":    true,
	"self_evaluation":      true,
}

var advisoryDescribers = map[agent.EventKind]func(map[string]any) string{
	"red_team_recommended": func(p map[string]any) string {
		return joinNonEmpty(" — ", payloadString(p, "reason"), payloadString(p, "hint"))
	},
	"reflexion": func(p map[string]any) string {
		return joinNonEmpty(" ", payloadString(p, "tool"), payloadString(p, "mode"), confidenceText(p))
	},
	"speculation_ready": func(p map[string]any) string { return payloadString(p, "summary") },
	"self_evaluation":   func(map[string]any) string { return "" },
	"budget_warning": func(p map[string]any) string {
		if u, ok := payloadNumber(p, "utilization"); ok {
			return fmt.Sprintf("Context budget %.0f%% used", u*100)
		}
		return "Context budget is running low"
	},
	"auto_compacted": func(p map[string]any) string {
		before, _ := payloadNumber(p, "tokens_before")
		after, _ := payloadNumber(p, "tokens_after")
		return fmt.Sprintf("Conversation compacted: %.0f -> %.0f tokens", before, after)
	},
	"auto_compact_failed": func(p map[string]any) string { return "Automatic compaction failed: " + payloadString(p, "error") },
	"pre_compact_failed":  func(p map[string]any) string { return "Pre-task compaction failed: " + payloadString(p, "error") },
	"tool_call_blocked": func(p map[string]any) string {
		return "Blocked " + joinNonEmpty(": ", payloadString(p, "tool"), payloadString(p, "reason"))
	},
	"checkpoint_failed": func(p map[string]any) string {
		return "Checkpoint before " + joinNonEmpty(" failed: ", payloadString(p, "tool"), payloadString(p, "error"))
	},
	"model_routed": func(p map[string]any) string {
		text := "Model switched " + joinNonEmpty(" -> ", payloadString(p, "from"), payloadString(p, "to"))
		if reason := payloadString(p, "reason"); reason != "" {
			text += " (" + reason + ")"
		}
		return text
	},
	"recovery": func(p map[string]any) string {
		return "Recovery: " + joinNonEmpty(" — ", payloadString(p, "what_went_wrong"), payloadString(p, "immediate_fix"))
	},
	"behavioral_flag":      func(p map[string]any) string { return "Response flagged by the " + payloadString(p, "wall") + " wall" },
	"learning_save_failed": func(p map[string]any) string { return "Could not save a learning: " + payloadString(p, "error") },
	"memory_archive_failed": func(p map[string]any) string {
		return "Could not archive a message to memory: " + payloadString(p, "error")
	},
	"cost_record_failed": func(p map[string]any) string { return "Could not record usage cost: " + payloadString(p, "error") },
}

// maxAdvisoryContent bounds the one-line description sent to clients.
const maxAdvisoryContent = 400

// advisoryEvent converts a bus event to a stream event, or reports false
// for kinds clients do not show.
func advisoryEvent(ev agent.BusEvent) (agent.StreamEvent, bool) {
	describe, ok := advisoryDescribers[ev.Kind]
	if !ok {
		return agent.StreamEvent{}, false
	}
	payload, _ := ev.Payload.(map[string]any)
	if payload == nil {
		payload = map[string]any{}
	}
	content := strings.TrimSpace(describe(payload))
	if len(content) > maxAdvisoryContent {
		content = content[:maxAdvisoryContent-3] + "..."
	}
	return agent.StreamEvent{Type: agent.EventAdvisory, Phase: string(ev.Kind), Content: content, Metadata: payload}, true
}

// mergeAgentAdvisories forwards events and, while the turn streams, the
// agent's advisory bus events. The returned channel closes when events
// closes; bus events arriving after that are dropped.
func mergeAgentAdvisories(ctx context.Context, a *agent.Agent, events <-chan agent.StreamEvent) <-chan agent.StreamEvent {
	if a == nil || a.Bus() == nil {
		return events
	}
	bus := a.Bus()
	sub := bus.Subscribe("", 64)
	busCh := sub.Ch
	out := make(chan agent.StreamEvent, 32)
	go func() {
		defer close(out)
		defer bus.Unsubscribe(sub)
		send := func(evt agent.StreamEvent) bool {
			select {
			case out <- evt:
				return true
			case <-ctx.Done():
				return false
			}
		}
		// forwardPending sends advisories already queued on the bus, so the
		// notices the agent published before finishing go out before the
		// terminal event.
		forwardPending := func() bool {
			for busCh != nil {
				select {
				case bev, ok := <-busCh:
					if !ok {
						busCh = nil
						return true
					}
					if adv, show := advisoryEvent(bev); show && !send(adv) {
						return false
					}
				default:
					return true
				}
			}
			return true
		}
		for {
			select {
			case evt, ok := <-events:
				if !ok {
					return
				}
				terminal := evt.Type == agent.EventDone || evt.Type == agent.EventError
				if terminal && !forwardPending() {
					go drainStream(events)
					return
				}
				if !send(evt) {
					go drainStream(events)
					return
				}
				if evt.Type == agent.EventError {
					// Clients treat an error as the end of the turn and
					// reject events after it; stop forwarding advisories.
					if busCh != nil {
						bus.Unsubscribe(sub)
						busCh = nil
					}
				}
			case bev, ok := <-busCh:
				if !ok {
					busCh = nil // bus closed; keep forwarding the stream
					continue
				}
				if adv, show := advisoryEvent(bev); show && !send(adv) {
					go drainStream(events)
					return
				}
			case <-ctx.Done():
				go drainStream(events)
				return
			}
		}
	}()
	return out
}

// drainStream unblocks an agent goroutine still sending after the client left.
func drainStream(events <-chan agent.StreamEvent) {
	for range events {
	}
}

func payloadString(p map[string]any, key string) string {
	if v, ok := p[key]; ok && v != nil {
		return strings.TrimSpace(fmt.Sprint(v))
	}
	return ""
}

func payloadNumber(p map[string]any, key string) (float64, bool) {
	switch v := p[key].(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}

func confidenceText(p map[string]any) string {
	if c, ok := payloadNumber(p, "confidence"); ok {
		return fmt.Sprintf("(confidence %.2f)", c)
	}
	return ""
}

func joinNonEmpty(sep string, parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, sep)
}

package seahorse

import (
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
)

func TestHistoryDepthWarningUsesAssembler(t *testing.T) {
	c := &HistoryCompactor{tok: tokenizer.NewEstimator(), opts: HistoryOptions{DepthWarningThreshold: 2}}
	tail := []providers.Message{{Role: "user", Content: "next"}, {Role: "assistant", Content: "ok"}}
	shallow := Node{Hash: "h1", Summary: Summary{Kind: KindCondensed, Depth: 1, Content: "s"}}
	out := c.withDepthWarning(append([]providers.Message{summaryMessage(shallow)}, tail...), shallow, 100000)
	if len(out) != 3 {
		t.Fatalf("depth 1 < threshold 2 must not add a warning, got %d messages", len(out))
	}
	deep := Node{Hash: "h2", Summary: Summary{Kind: KindCondensed, Depth: 3, Content: "s"}}
	in := append([]providers.Message{summaryMessage(deep)}, tail...)
	out = c.withDepthWarning(in, deep, 100000)
	if len(out) != 4 || out[1].Role != "system" || !strings.Contains(out[1].Content, "3-level summarization") {
		t.Fatalf("want summary, warning, tail; got %+v", out)
	}
	if out[0].Content != summaryMessage(deep).Content || !validOutput(out, deep) {
		t.Fatal("summary marker must stay first and unchanged so replay validation still passes")
	}
	if len(in) != 3 {
		t.Fatal("input slice must not be modified")
	}
}

func TestHistoryDepthWarningThresholdConfigurable(t *testing.T) {
	c := &HistoryCompactor{tok: tokenizer.NewEstimator(), opts: HistoryOptions{DepthWarningThreshold: 1}}
	n := Node{Hash: "h", Summary: Summary{Kind: KindCondensed, Depth: 1}}
	out := c.withDepthWarning([]providers.Message{summaryMessage(n), {Role: "user", Content: "x"}}, n, 100000)
	if len(out) != 3 {
		t.Fatalf("threshold 1 should warn at depth 1, got %d messages", len(out))
	}
}

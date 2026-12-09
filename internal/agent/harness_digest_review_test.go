package agent

import (
	"strings"
	"testing"
)

// One auto-compaction emits "compact" and then "auto_compacted" with the
// same numbers; the model should get one note, not two.
func TestHarnessDigestOneNotePerCompaction(t *testing.T) {
	d := NewHarnessDigest(HarnessDigestConfig{})
	d.Observe("compact", map[string]any{"tokens_before": 9000, "tokens_after": 2000})
	d.Observe("auto_compacted", map[string]any{"tokens_before": 9000, "tokens_after": 2000})
	d.Observe("pre_compact_done", map[string]any{})
	got := d.Take()
	if len(got) != 1 || !strings.Contains(got[0].Text, "9000 → 2000") {
		t.Fatalf("want one compaction note, got %+v", got)
	}
	// A later compaction (after the first note was taken) is reported again.
	d.Observe("compact", map[string]any{"tokens_before": 8000, "tokens_after": 1500})
	if again := d.Take(); len(again) != 1 {
		t.Fatalf("second compaction dropped: %+v", again)
	}
}

// The truth-source wall emits its excerpts as []string; they render as text.
func TestHarnessDigestFlagExcerptsReadable(t *testing.T) {
	text := formatDigestEvent("behavioral_flag", map[string]any{"wall": "truthsource", "severity": "high", "excerpts": []string{"tests pass", "deployed to prod"}})
	if !strings.Contains(text, "Flagged text: tests pass; deployed to prod") || strings.Contains(text, "[tests") {
		t.Fatalf("excerpts not rendered as text: %q", text)
	}
}

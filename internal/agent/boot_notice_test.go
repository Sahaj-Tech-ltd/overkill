package agent

import "testing"

func TestBootNoticeExpiresAfterTurns(t *testing.T) {
	a := New(Config{Provider: &mockProvider{}})
	defer a.Shutdown()
	a.SetBootNotice("recalibrate", 2)
	if a.BootNotice() != "recalibrate" {
		t.Fatal("notice not set")
	}
	a.consumeBootNoticeTurn()
	if a.BootNotice() == "" {
		t.Fatal("notice expired too early")
	}
	a.consumeBootNoticeTurn()
	if a.BootNotice() != "" {
		t.Fatal("notice should expire after 2 turns")
	}
	a.SetBootNotice("x", 0)
	if a.BootNotice() != "" {
		t.Fatal("turns<=0 clears")
	}
}

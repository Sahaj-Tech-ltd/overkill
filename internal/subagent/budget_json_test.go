package subagent

import (
	"encoding/json"
	"testing"
	"time"
)

func TestContractBudgetWallSecondsAreSeconds(t *testing.T) {
	var b ContractBudget
	if err := json.Unmarshal([]byte(`{"tokens":5,"steps":2,"wall_seconds":90}`), &b); err != nil {
		t.Fatal(err)
	}
	if b.WallSeconds != 90*time.Second || b.Tokens != 5 || b.Steps != 2 {
		t.Fatalf("got %+v", b)
	}
	out, _ := json.Marshal(b)
	if string(out) != `{"tokens":5,"steps":2,"wall_seconds":90}` {
		t.Fatalf("round trip %s", out)
	}
}

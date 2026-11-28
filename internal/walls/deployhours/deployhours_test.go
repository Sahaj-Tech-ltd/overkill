package deployhours

import (
	"strings"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

func gateAt(t *testing.T, cfg config.DeployHoursConfig, at time.Time, branch string) *Gate {
	t.Helper()
	g, err := New(cfg, WithClock(func() time.Time { return at }), WithBranchResolver(func() string { return branch }))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func utcCfg() config.DeployHoursConfig {
	cfg := config.DefaultDeployHours()
	cfg.Timezone = "UTC"
	return cfg
}

// 2026-11-27 is a Friday.
var (
	friLate    = time.Date(2026, 11, 27, 23, 30, 0, 0, time.UTC)
	friEvening = time.Date(2026, 11, 27, 17, 0, 0, 0, time.UTC)
	satEarly   = time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)
	tueNoon    = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	thuEvening = time.Date(2026, 11, 26, 17, 0, 0, 0, time.UTC)
)

func TestWindows(t *testing.T) {
	cases := []struct {
		at     time.Time
		active bool
		name   string
	}{
		{friLate, true, "late night"},
		{friEvening, true, "Friday evening"},
		{satEarly, true, "late night"},
		{tueNoon, false, ""},
		{thuEvening, false, ""},
		{time.Date(2026, 11, 24, 5, 59, 0, 0, time.UTC), true, "late night"},
		{time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC), false, ""},
		{time.Date(2026, 11, 24, 22, 0, 0, 0, time.UTC), true, "late night"},
	}
	for _, c := range cases {
		g := gateAt(t, utcCfg(), c.at, "main")
		name, ok := g.ActiveWindow(c.at)
		if ok != c.active || (ok && !strings.HasPrefix(name, c.name)) {
			t.Errorf("%s: got %q %v, want %q %v", c.at, name, ok, c.name, c.active)
		}
	}
}

func TestWrappingWindowWithDays(t *testing.T) {
	cfg := utcCfg()
	cfg.Windows = []config.DeployHourWindow{{Name: "fri night", Days: []string{"fri"}, Start: "20:00", End: "04:00"}}
	g := gateAt(t, cfg, satEarly, "")
	if _, ok := g.ActiveWindow(satEarly); !ok {
		t.Fatal("Saturday 03:00 is inside a Friday window that runs to 04:00")
	}
	if _, ok := g.ActiveWindow(time.Date(2026, 11, 27, 3, 0, 0, 0, time.UTC)); ok {
		t.Fatal("Friday 03:00 belongs to Thursday's night, which is not configured")
	}
}

func TestTimezone(t *testing.T) {
	cfg := config.DefaultDeployHours()
	cfg.Timezone = "Asia/Kolkata"                        // UTC+05:30
	at := time.Date(2026, 11, 24, 17, 0, 0, 0, time.UTC) // 22:30 in Kolkata
	g := gateAt(t, cfg, at, "main")
	if name, ok := g.ActiveWindow(at); !ok || !strings.Contains(name, "Asia/Kolkata") {
		t.Fatalf("want late night in Asia/Kolkata, got %q %v", name, ok)
	}
}

func TestClassify(t *testing.T) {
	g := gateAt(t, utcCfg(), friLate, "main")
	feature := gateAt(t, utcCfg(), friLate, "feature/x")
	cases := []struct {
		g     *Gate
		a     Action
		risky bool
		cat   string
	}{
		{g, Action{Tool: "shell", Command: "git push"}, true, "push"},
		{feature, Action{Tool: "shell", Command: "git push"}, false, ""},
		{feature, Action{Tool: "shell", Command: "git push origin feature/x"}, false, ""},
		{feature, Action{Tool: "shell", Command: "git push origin feature/x:main"}, true, "push"},
		{feature, Action{Tool: "shell", Command: "git push -u origin release/2.1"}, true, "push"},
		{feature, Action{Tool: "shell", Command: "git push --force origin feature/x"}, true, "force push"},
		{feature, Action{Tool: "shell", Command: "git push origin +feature/x"}, true, "force push"},
		{feature, Action{Tool: "shell", Command: "go test ./... && git -C repo push origin main"}, true, "push"},
		{feature, Action{Tool: "shell", Command: `sh -c "git push origin main"`}, true, "push"},
		{feature, Action{Tool: "shell", Command: `bash -c 'git push origin feature/x'`}, false, ""},
		{feature, Action{Tool: "shell", Command: "git push -fu origin feature/x"}, true, "force push"},
		{feature, Action{Tool: "shell", Command: "git push -u origin feature/x"}, false, ""},
		{feature, Action{Tool: "shell", Command: "git push origin :old-feature"}, true, "push"},
		{feature, Action{Tool: "shell", Command: "kubectl apply -f deploy.yaml"}, true, "deploy"},
		{feature, Action{Tool: "shell", Command: "kubectl get pods"}, false, ""},
		{feature, Action{Tool: "shell", Command: "terraform plan"}, false, ""},
		{feature, Action{Tool: "shell", Command: "terraform apply -auto-approve"}, true, "deploy"},
		{feature, Action{Tool: "shell", Command: "npm publish"}, true, "deploy"},
		{feature, Action{Tool: "shell", Command: "make deploy"}, true, "deploy"},
		{feature, Action{Tool: "shell", Command: "echo deploy"}, false, ""},
		{g, Action{Tool: "git", GitPush: true}, true, "push"},
		{feature, Action{Tool: "git", GitPush: true}, false, ""},
		{gateAt(t, utcCfg(), friLate, ""), Action{Tool: "git", GitPush: true}, true, "push"},
		{feature, Action{Tool: "fs", Paths: []string{"internal/auth/session.go"}}, true, "file"},
		{feature, Action{Tool: "fs", Paths: []string{`C:\repo\db\migrations\0004_users.sql`}}, true, "file"},
		{feature, Action{Tool: "fs", Paths: []string{"/home/me/repo/.github/workflows/deploy.yml"}}, true, "file"},
		{feature, Action{Tool: "fs", Paths: []string{"src/auth.ts"}}, true, "file"},
		{feature, Action{Tool: "fs", Paths: []string{"src/author.ts", "README.md"}}, false, ""},
		{feature, Action{Tool: "fs", Paths: []string{"infra/main.tf"}}, true, "file"},
	}
	for _, c := range cases {
		v := c.g.Classify(c.a)
		if v.Risky != c.risky || v.Category != c.cat {
			t.Errorf("%+v: got risky=%v cat=%q (%s), want %v %q", c.a, v.Risky, v.Category, v.Detail, c.risky, c.cat)
		}
	}
}

func TestCheckAppliesWindowAndAction(t *testing.T) {
	push := Action{Tool: "shell", Command: "git push origin main"}
	v := gateAt(t, utcCfg(), tueNoon, "main").Check(push)
	if !v.Risky || v.Active || v.Reason() != "" {
		t.Fatalf("Tuesday noon: risky but not active, got %+v", v)
	}
	v = gateAt(t, utcCfg(), friLate, "main").Check(push)
	if !v.Active || v.Block || !strings.Contains(v.Reason(), "needs your explicit approval") || !strings.Contains(v.Reason(), "late night") {
		t.Fatalf("Friday late: confirm, got %+v %q", v, v.Reason())
	}
	cfg := utcCfg()
	cfg.Action = config.DeployHoursBlock
	v = gateAt(t, cfg, friLate, "main").Check(push)
	if !v.Active || !v.Block || !strings.Contains(v.Reason(), "is blocked") {
		t.Fatalf("block action, got %+v", v)
	}
	cfg = utcCfg()
	cfg.Enabled = false
	if v = gateAt(t, cfg, friLate, "main").Check(push); v.Risky || v.Active {
		t.Fatalf("disabled gate never applies, got %+v", v)
	}
	if v = gateAt(t, utcCfg(), friLate, "main").Check(Action{Tool: "shell", Command: "ls"}); v.Active {
		t.Fatalf("a safe command is never gated, got %+v", v)
	}
}

func TestDescribe(t *testing.T) {
	d := gateAt(t, config.DefaultDeployHours(), tueNoon, "").Describe()
	for _, want := range []string{"late night every day 22:00-06:00", "Friday evening Fri 16:00-24:00", "local time", "asks for explicit approval", "main"} {
		if !strings.Contains(d, want) {
			t.Errorf("Describe() = %q, missing %q", d, want)
		}
	}
}

func TestInvalidConfig(t *testing.T) {
	cfg := config.DefaultDeployHours()
	cfg.Windows = []config.DeployHourWindow{{Start: "9", End: "10:00"}}
	if _, err := New(cfg); err == nil {
		t.Fatal("bad clock must be rejected")
	}
}

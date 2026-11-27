package claudecode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain doubles as a fake Claude Code executable for runner tests.
func TestMain(m *testing.M) {
	if os.Getenv("FAKE_CLAUDE") == "1" {
		prompt, _ := io.ReadAll(os.Stdin)
		fmt.Printf(`{"type":"result","subtype":"success","is_error":false,"result":%q,"session_id":"s1","num_turns":2,"duration_ms":5,"total_cost_usd":0.01}`,
			filepath.Base(os.Getenv("CLAUDE_CONFIG_DIR"))+":"+string(prompt)+":key="+os.Getenv("ANTHROPIC_API_KEY"))
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestStoreRolesAndRemoval(t *testing.T) {
	store := NewStore(t.TempDir())
	main, err := store.Add(Account{Name: "main", Role: RoleMain})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Add(Account{Name: "other", Role: RoleMain}); err == nil {
		t.Fatal("second main account was accepted")
	}
	if _, err := store.Add(Account{Name: "../evil", Role: RoleSub}); err == nil {
		t.Fatal("path-like account name was accepted")
	}
	if _, err := store.Add(Account{Name: "sub1", Role: RoleSub}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Add(Account{Name: "checker", Provider: ProviderCodex, Role: RoleReviewer}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Add(Account{Name: "bad", Provider: ProviderCodex, Role: RoleMain}); err == nil {
		t.Fatal("codex account was accepted as lead")
	}
	subs, err := store.Subs()
	if err != nil || len(subs) != 1 || subs[0].Name != "sub1" {
		t.Fatalf("subs = %+v, err = %v", subs, err)
	}
	if _, err := store.Remove("main"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(main.ConfigDir); err != nil {
		t.Fatalf("removal must keep the profile folder: %v", err)
	}
}

func TestEnvIsolatesAccount(t *testing.T) {
	env := Env([]string{"PATH=x", "ANTHROPIC_API_KEY=secret", "claude_config_dir=old", "CLAUDECODE=1"}, Account{ConfigDir: "profile"})
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "secret") || strings.Contains(joined, "old") || strings.Contains(joined, "CLAUDECODE") {
		t.Fatalf("env leaked: %v", env)
	}
	if !strings.Contains(joined, "CLAUDE_CONFIG_DIR=profile") || !strings.Contains(joined, "PATH=x") {
		t.Fatalf("env incomplete: %v", env)
	}
}

func TestRunnerUsesAccountProfile(t *testing.T) {
	t.Setenv("FAKE_CLAUDE", "1")
	t.Setenv("ANTHROPIC_API_KEY", "leak")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runner := &Runner{Binary: exe}
	result, err := runner.Run(context.Background(), Account{Name: "a", ConfigDir: filepath.Join(t.TempDir(), "profile-a")}, RunRequest{Prompt: "hello", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "profile-a:hello:key=" || result.IsError || result.NumTurns != 2 {
		t.Fatalf("result = %+v", result)
	}
}

type scriptedRunner struct {
	mu    sync.Mutex
	calls []string
	reply func(Account) (RunResult, error)
}

func (r *scriptedRunner) Run(_ context.Context, account Account, _ RunRequest) (RunResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, account.Name)
	r.mu.Unlock()
	return r.reply(account)
}

func TestPoolFailsOverOnlyBeforeWork(t *testing.T) {
	accounts := []Account{{Name: "a"}, {Name: "b"}}
	limited := &scriptedRunner{reply: func(a Account) (RunResult, error) {
		if a.Name == "a" {
			return RunResult{Account: "a", IsError: true, Text: "You've hit your limit", NumTurns: 1}, nil
		}
		return RunResult{Account: a.Name, Text: "ok"}, nil
	}}
	result, err := NewPool(accounts, limited).Delegate(context.Background(), "", RunRequest{Prompt: "x"})
	if err != nil || result.Account != "b" {
		t.Fatalf("result = %+v, err = %v", result, err)
	}

	midTask := &scriptedRunner{reply: func(a Account) (RunResult, error) {
		return RunResult{Account: a.Name, IsError: true, Text: "rate limit", NumTurns: 5}, nil
	}}
	if _, err := NewPool(accounts, midTask).Delegate(context.Background(), "", RunRequest{Prompt: "x"}); err != nil {
		t.Fatal(err)
	}
	if len(midTask.calls) != 1 {
		t.Fatalf("task that already worked was retried: %v", midTask.calls)
	}
}

func TestPoolRejectsNonSubAccount(t *testing.T) {
	pool := NewPool([]Account{{Name: "a"}}, &scriptedRunner{reply: func(Account) (RunResult, error) { return RunResult{}, errors.New("unreachable") }})
	if _, err := pool.Delegate(context.Background(), "main", RunRequest{Prompt: "x"}); err == nil {
		t.Fatal("delegating to a non-sub account succeeded")
	}
}

func TestMCPServerDelegatesInParallel(t *testing.T) {
	var wait sync.WaitGroup
	wait.Add(2)
	runner := &scriptedRunner{reply: func(a Account) (RunResult, error) {
		wait.Done()
		done := make(chan struct{})
		go func() { wait.Wait(); close(done) }()
		select {
		case <-done:
			return RunResult{Account: a.Name, Text: "done", NumTurns: 1}, nil
		case <-time.After(5 * time.Second):
			return RunResult{}, errors.New("calls were not concurrent")
		}
	}}
	server := &MCPServer{Pool: NewPool([]Account{{Name: "a"}, {Name: "b"}}, runner), WorkDir: t.TempDir()}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() { _ = server.Serve(context.Background(), inR, outW); outW.Close() }()
	go func() {
		for _, line := range []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"delegate","arguments":{"task":"one"}}}`,
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"delegate","arguments":{"task":"two"}}}`,
		} {
			fmt.Fprintln(inW, line)
		}
	}()

	seen := map[string]string{}
	scanner := bufio.NewScanner(outR)
	for len(seen) < 4 && scanner.Scan() {
		var resp struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		seen[string(resp.ID)] = string(resp.Result)
	}
	inW.Close()
	if !strings.Contains(seen["1"], "2025-06-18") || !strings.Contains(seen["2"], `"delegate"`) {
		t.Fatalf("handshake responses: %v", seen)
	}
	for _, id := range []string{"3", "4"} {
		if !strings.Contains(seen[id], "done") || strings.Contains(seen[id], `"isError":true`) {
			t.Fatalf("call %s: %s", id, seen[id])
		}
	}
}

func TestAnyJobAccountsTakeDelegatedWorkExceptTheCaller(t *testing.T) {
	store := NewStore(t.TempDir())
	for _, a := range []Account{{Name: "c1"}, {Name: "c2"}, {Name: "helper", Role: RoleSub}, {Name: "cx", Provider: ProviderCodex}} {
		if _, err := store.Add(a); err != nil {
			t.Fatalf("add %s: %v", a.Name, err)
		}
	}
	t.Setenv(DelegateExcludeEnv, "c1")
	subs, err := store.Subs()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range subs {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "c2,helper" {
		t.Fatalf("subs = %v, want c2,helper (no caller, no codex)", names)
	}
}

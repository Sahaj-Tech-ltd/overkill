package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// BinaryEnv overrides Claude Code executable discovery.
const BinaryEnv = "OVERKILL_CLAUDE_BIN"

// DefaultPermissionMode lets sub-accounts edit files but not run unapproved
// shell commands, because a headless run has nobody to answer a prompt.
const DefaultPermissionMode = "acceptEdits"

// FindBinary locates the Claude Code executable.
func FindBinary() (string, error) {
	if path := strings.TrimSpace(os.Getenv(BinaryEnv)); path != "" {
		return path, nil
	}
	if path, err := exec.LookPath("claude"); err == nil {
		return path, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		name := "claude"
		if runtime.GOOS == "windows" {
			name = "claude.exe"
		}
		path := filepath.Join(home, ".local", "bin", name)
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path, nil
		}
	}
	return "", errors.New("Claude Code executable not found: install it or set " + BinaryEnv)
}

// isolatedEnvKeys would otherwise override the profile's own login or make the
// child believe it is nested inside the parent session.
var isolatedEnvKeys = map[string]bool{
	"CLAUDE_CONFIG_DIR":       true,
	"ANTHROPIC_API_KEY":       true,
	"ANTHROPIC_AUTH_TOKEN":    true,
	"CLAUDE_CODE_OAUTH_TOKEN": true,
	"CLAUDECODE":              true,
	"CLAUDE_CODE_ENTRYPOINT":  true,
	"CLAUDE_CODE_SSE_PORT":    true,
}

// Env returns the process environment bound to one account.
func Env(base []string, account Account) []string {
	env := make([]string, 0, len(base)+1)
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok && isolatedEnvKeys[strings.ToUpper(key)] {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "CLAUDE_CONFIG_DIR="+account.ConfigDir)
}

// AuthStatus is the non-sensitive part of `claude auth status`.
type AuthStatus struct {
	LoggedIn         bool   `json:"loggedIn"`
	AuthMethod       string `json:"authMethod"`
	Email            string `json:"email"`
	SubscriptionType string `json:"subscriptionType"`
}

// Status reports whether an account is logged in.
func Status(ctx context.Context, binary string, account Account) (AuthStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "auth", "status", "--json")
	cmd.Env = Env(os.Environ(), account)
	cmd.WaitDelay = 2 * time.Second
	// A logged-out profile exits non-zero but still prints valid JSON.
	out, runErr := cmd.Output()
	var status AuthStatus
	if err := json.Unmarshal(bytes.TrimSpace(out), &status); err != nil {
		if runErr != nil {
			return AuthStatus{}, fmt.Errorf("claude auth status: %w", runErr)
		}
		return AuthStatus{}, fmt.Errorf("claude auth status: parse: %w", err)
	}
	return status, nil
}

// RunRequest is one headless task.
type RunRequest struct {
	Prompt  string
	WorkDir string
	Model   string
	Timeout time.Duration
}

// RunResult is the outcome of a headless task.
type RunResult struct {
	Account    string  `json:"account"`
	Text       string  `json:"text"`
	IsError    bool    `json:"is_error"`
	SessionID  string  `json:"session_id,omitempty"`
	NumTurns   int     `json:"num_turns"`
	DurationMs int64   `json:"duration_ms"`
	CostUSD    float64 `json:"cost_usd"`
}

type cliResult struct {
	Type         string  `json:"type"`
	Subtype      string  `json:"subtype"`
	IsError      bool    `json:"is_error"`
	Result       string  `json:"result"`
	SessionID    string  `json:"session_id"`
	NumTurns     int     `json:"num_turns"`
	DurationMs   int64   `json:"duration_ms"`
	TotalCostUSD float64 `json:"total_cost_usd"`
}

// Runner executes tasks through the Claude Code CLI.
type Runner struct {
	Binary string
}

// RunArgs builds the headless argument list. Sub-agents get no MCP servers, so
// a sub-account can never delegate onward and recurse.
func RunArgs(account Account, req RunRequest) []string {
	mode := account.PermissionMode
	if mode == "" {
		mode = DefaultPermissionMode
	}
	args := []string{"-p", "--output-format", "json", "--permission-mode", mode, "--strict-mcp-config"}
	model := req.Model
	if model == "" {
		model = account.Model
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	return args
}

// Run executes one task on one account. The prompt travels over stdin so it
// never appears in process listings.
func (r *Runner) Run(ctx context.Context, account Account, req RunRequest) (RunResult, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return RunResult{}, errors.New("task is empty")
	}
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, r.Binary, RunArgs(account, req)...)
	cmd.Dir = req.WorkDir
	cmd.Env = Env(os.Environ(), account)
	cmd.Stdin = strings.NewReader(req.Prompt)
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	runErr := cmd.Run()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return RunResult{Account: account.Name, IsError: true, DurationMs: time.Since(start).Milliseconds()},
			fmt.Errorf("account %s: %w", account.Name, ctxErr)
	}
	parsed, parseErr := parseResult(stdout.Bytes())
	if parseErr != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if runErr != nil {
			return RunResult{Account: account.Name, IsError: true}, fmt.Errorf("account %s: %w: %s", account.Name, runErr, truncate(detail, 800))
		}
		return RunResult{Account: account.Name, IsError: true}, fmt.Errorf("account %s: %w", account.Name, parseErr)
	}
	result := RunResult{
		Account:    account.Name,
		Text:       parsed.Result,
		IsError:    parsed.IsError || runErr != nil,
		SessionID:  parsed.SessionID,
		NumTurns:   parsed.NumTurns,
		DurationMs: parsed.DurationMs,
		CostUSD:    parsed.TotalCostUSD,
	}
	if result.Text == "" && result.IsError {
		result.Text = parsed.Subtype
	}
	return result, nil
}

func parseResult(out []byte) (cliResult, error) {
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		var parsed cliResult
		if json.Unmarshal(bytes.TrimSpace(lines[i]), &parsed) == nil && parsed.Type == "result" {
			return parsed, nil
		}
	}
	return cliResult{}, errors.New("no result in Claude Code output")
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "..."
}

// TaskRunner is the part of Runner the pool depends on.
type TaskRunner interface {
	Run(ctx context.Context, account Account, req RunRequest) (RunResult, error)
}

// Pool spreads tasks across sub-accounts, preferring the least busy.
type Pool struct {
	mu       sync.Mutex
	accounts []Account
	active   map[string]int
	next     int
	runner   TaskRunner
}

// NewPool creates a pool over the given sub-accounts.
func NewPool(accounts []Account, runner TaskRunner) *Pool {
	return &Pool{accounts: accounts, active: make(map[string]int), runner: runner}
}

// Accounts returns the pool members.
func (p *Pool) Accounts() []Account { return append([]Account(nil), p.accounts...) }

// order returns candidates, least busy first, rotating between equals.
func (p *Pool) order() []Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.accounts)
	ordered := make([]Account, 0, n)
	for i := 0; i < n; i++ {
		ordered = append(ordered, p.accounts[(p.next+i)%n])
	}
	for i := 1; i < n; i++ {
		for j := i; j > 0 && p.active[ordered[j].Name] < p.active[ordered[j-1].Name]; j-- {
			ordered[j], ordered[j-1] = ordered[j-1], ordered[j]
		}
	}
	if n > 0 {
		p.next = (p.next + 1) % n
	}
	return ordered
}

func (p *Pool) track(name string, delta int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.active[name] += delta
}

// Delegate runs a task on the named sub-account, or picks one. An automatically
// chosen account that hits a limit before doing real work fails over to the
// next. Tasks that already took turns never retry, since they may have edited.
func (p *Pool) Delegate(ctx context.Context, name string, req RunRequest) (RunResult, error) {
	var candidates []Account
	if name != "" {
		for _, account := range p.accounts {
			if account.Name == name {
				candidates = []Account{account}
			}
		}
		if candidates == nil {
			return RunResult{}, fmt.Errorf("%q is not a sub-account", name)
		}
	} else {
		candidates = p.order()
	}
	if len(candidates) == 0 {
		return RunResult{}, errors.New("no sub-accounts: run `overkill claude add <name>`")
	}
	var result RunResult
	var err error
	for _, account := range candidates {
		p.track(account.Name, 1)
		result, err = p.runner.Run(ctx, account, req)
		p.track(account.Name, -1)
		if ctx.Err() != nil || !shouldFailOver(result, err) {
			return result, err
		}
	}
	return result, err
}

func shouldFailOver(result RunResult, err error) bool {
	if err == nil && !result.IsError {
		return false
	}
	if result.NumTurns > 1 {
		return false
	}
	text := strings.ToLower(result.Text)
	if err != nil {
		text += " " + strings.ToLower(err.Error())
	}
	for _, marker := range []string{"rate limit", "usage limit", "limit reached", "hit your limit", "429", "overloaded", "not logged in", "please run /login"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

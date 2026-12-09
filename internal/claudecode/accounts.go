// Package claudecode runs the official Claude Code CLI under several isolated
// account profiles. Each profile is a CLAUDE_CONFIG_DIR: login happens through
// Claude Code itself, and this package never reads or copies its credentials.
package claudecode

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Role says how an account participates in a team.
type Role string

const (
	RoleMain     Role = "main"     // lead builder; delegates to helpers
	RoleSub      Role = "sub"      // helper builder for the lead
	RoleReviewer Role = "reviewer" // checks and red-teams the lead's work
	RoleOperator Role = "operator" // browser and computer use
	RoleAny      Role = ""         // no standing role: does whatever it is asked
)

// Provider names the CLI an account runs.
type Provider string

const (
	ProviderClaude Provider = "claude"
	ProviderCodex  Provider = "codex"
)

// providerRoles lists the roles each provider supports. Delegation to helpers
// runs through Claude Code, and computer use through Codex.
var providerRoles = map[Provider][]Role{
	ProviderClaude: {RoleAny, RoleMain, RoleSub, RoleReviewer},
	ProviderCodex:  {RoleAny, RoleReviewer, RoleOperator},
}

// StoreDirEnv overrides the default account store location.
const StoreDirEnv = "OVERKILL_AGENT_ACCOUNTS_DIR"

// Account is one Claude Code or Codex login profile. ConfigDir becomes
// CLAUDE_CONFIG_DIR or CODEX_HOME for that account's processes.
type Account struct {
	Name           string   `json:"name"`
	Provider       Provider `json:"provider,omitempty"`
	Role           Role     `json:"role"`
	ConfigDir      string   `json:"config_dir"`
	Model          string   `json:"model,omitempty"`
	PermissionMode string   `json:"permission_mode,omitempty"`
}

// ProviderOrDefault treats records without a provider as Claude Code.
func (a Account) ProviderOrDefault() Provider {
	if a.Provider == "" {
		return ProviderClaude
	}
	return a.Provider
}

var accountName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// Store persists account metadata. It holds no credentials.
type Store struct {
	mu   sync.Mutex
	root string
}

// DefaultStoreDir returns the account store directory.
func DefaultStoreDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv(StoreDirEnv)); dir != "" {
		return filepath.Abs(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("claude accounts: resolve home: %w", err)
	}
	return filepath.Join(home, ".overkill", "agent-accounts"), nil
}

// NewStore opens a store rooted at dir.
func NewStore(dir string) *Store { return &Store{root: dir} }

// Root returns the store directory.
func (s *Store) Root() string { return s.root }

func (s *Store) path() string { return filepath.Join(s.root, "accounts.json") }

// List returns accounts with the main account first, then by name.
func (s *Store) List() ([]Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

func (s *Store) load() ([]Account, error) {
	data, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claude accounts: read: %w", err)
	}
	var accounts []Account
	if err := json.Unmarshal(data, &accounts); err != nil {
		return nil, fmt.Errorf("claude accounts: parse %s: %w", s.path(), err)
	}
	sortAccounts(accounts)
	return accounts, nil
}

func sortAccounts(accounts []Account) {
	sort.SliceStable(accounts, func(i, j int) bool {
		if (accounts[i].Role == RoleMain) != (accounts[j].Role == RoleMain) {
			return accounts[i].Role == RoleMain
		}
		return accounts[i].Name < accounts[j].Name
	})
}

func (s *Store) save(accounts []Account) error {
	if err := os.MkdirAll(s.root, 0o700); err != nil {
		return fmt.Errorf("claude accounts: create store: %w", err)
	}
	data, err := json.MarshalIndent(accounts, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.root, "accounts-*.tmp")
	if err != nil {
		return fmt.Errorf("claude accounts: save: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("claude accounts: save: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("claude accounts: save: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.path()); err != nil {
		return fmt.Errorf("claude accounts: save: %w", err)
	}
	return nil
}

// Add registers an account. An empty ConfigDir gets an isolated profile folder.
func (s *Store) Add(account Account) (Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !accountName.MatchString(account.Name) {
		return Account{}, fmt.Errorf("invalid account name %q: use lowercase letters, digits, - or _", account.Name)
	}
	if account.Provider == "" {
		account.Provider = ProviderClaude
	}
	roles, ok := providerRoles[account.Provider]
	if !ok {
		return Account{}, fmt.Errorf("invalid provider %q: use claude or codex", account.Provider)
	}
	allowed := false
	for _, role := range roles {
		allowed = allowed || role == account.Role
	}
	if !allowed {
		return Account{}, fmt.Errorf("a %s account cannot have role %q (allowed: %v)", account.Provider, account.Role, roles)
	}
	accounts, err := s.load()
	if err != nil {
		return Account{}, err
	}
	for _, existing := range accounts {
		if existing.Name == account.Name {
			return Account{}, fmt.Errorf("account %q already exists", account.Name)
		}
		if account.Role == RoleMain && existing.Role == RoleMain {
			return Account{}, fmt.Errorf("account %q is already the main account", existing.Name)
		}
	}
	if account.ConfigDir == "" {
		account.ConfigDir = filepath.Join(s.root, "profiles", account.Name)
	}
	if account.ConfigDir, err = filepath.Abs(account.ConfigDir); err != nil {
		return Account{}, fmt.Errorf("claude accounts: config dir: %w", err)
	}
	if err := os.MkdirAll(account.ConfigDir, 0o700); err != nil {
		return Account{}, fmt.Errorf("claude accounts: create profile: %w", err)
	}
	accounts = append(accounts, account)
	sortAccounts(accounts)
	if err := s.save(accounts); err != nil {
		return Account{}, err
	}
	return account, nil
}

// Remove unregisters an account. Its profile folder, including its login, is
// left on disk so removal can never destroy a session by accident.
func (s *Store) Remove(name string) (Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	accounts, err := s.load()
	if err != nil {
		return Account{}, err
	}
	for i, account := range accounts {
		if account.Name == name {
			accounts = append(accounts[:i], accounts[i+1:]...)
			return account, s.save(accounts)
		}
	}
	return Account{}, fmt.Errorf("account %q not found", name)
}

// Get returns one account by name.
func (s *Store) Get(name string) (Account, error) {
	accounts, err := s.List()
	if err != nil {
		return Account{}, err
	}
	for _, account := range accounts {
		if account.Name == name {
			return account, nil
		}
	}
	return Account{}, fmt.Errorf("account %q not found", name)
}

// Main returns the main account.
func (s *Store) Main() (Account, error) {
	accounts, err := s.List()
	if err != nil {
		return Account{}, err
	}
	for _, account := range accounts {
		if account.Role == RoleMain {
			return account, nil
		}
	}
	return Account{}, errors.New("no main account: run `overkill claude add <name> --role main`")
}

// DelegateExcludeEnv names an account (the caller) that Subs leaves out, so a
// lead with no fixed role does not delegate to itself.
const DelegateExcludeEnv = "OVERKILL_DELEGATE_EXCLUDE"

// Subs returns the Claude Code helper accounts the lead can delegate to:
// helper accounts and accounts with no fixed role, except the caller.
func (s *Store) Subs() ([]Account, error) {
	accounts, err := s.List()
	if err != nil {
		return nil, err
	}
	var subs []Account
	for _, account := range accounts {
		if (account.Role == RoleSub || account.Role == RoleAny) && account.ProviderOrDefault() == ProviderClaude && account.Name != os.Getenv(DelegateExcludeEnv) {
			subs = append(subs, account)
		}
	}
	return subs, nil
}

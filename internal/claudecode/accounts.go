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

// Role says how an account participates in delegation.
type Role string

const (
	RoleMain Role = "main"
	RoleSub  Role = "sub"
)

// StoreDirEnv overrides the default account store location.
const StoreDirEnv = "OVERKILL_CLAUDE_ACCOUNTS_DIR"

// Account is one Claude Code login profile.
type Account struct {
	Name           string `json:"name"`
	Role           Role   `json:"role"`
	ConfigDir      string `json:"config_dir"`
	Model          string `json:"model,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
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
	return filepath.Join(home, ".overkill", "claude-accounts"), nil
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
	if account.Role != RoleMain && account.Role != RoleSub {
		return Account{}, fmt.Errorf("invalid role %q: use main or sub", account.Role)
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

// Subs returns the sub-accounts.
func (s *Store) Subs() ([]Account, error) {
	accounts, err := s.List()
	if err != nil {
		return nil, err
	}
	var subs []Account
	for _, account := range accounts {
		if account.Role == RoleSub {
			subs = append(subs, account)
		}
	}
	return subs, nil
}

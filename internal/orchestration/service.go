// Package orchestration wires the multi-agent exclusives for one session:
// LATS multi-branch races (internal/lats) with real per-branch git worktrees
// and separate child agents, contract-driven children started outside the
// model (the desktop contract editor), and the FileStateTracker conflict view.
//
// It sits above subagent, lats, worktree and tools so neither of those has
// to import the others. cmd/overkill builds one Service per session runtime;
// internal/api reads it for the orchestration.* RPCs and exclusives.status,
// and the tools factory registers lats_race against it.
package orchestration

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/Sahaj-Tech-ltd/overkill/internal/worktree"
	"github.com/google/uuid"
)

// Isolator allocates a git worktree on its own branch. *worktree.Manager
// implements it.
type Isolator interface {
	Isolate(task string) (*worktree.Isolation, error)
}

// BranchWorkerFactory builds the child agent for one LATS branch working in
// workdir (the branch's worktree).
type BranchWorkerFactory func(workdir string, cfg subagent.RealWorkerConfig) (subagent.WorkerRunner, error)

// Options configures a Service.
type Options struct {
	SessionID string
	Workspace string
	Manager   *subagent.Manager
	// Worktrees is nil outside git repositories; LATS then reports itself
	// unavailable with the reason.
	Worktrees    Isolator
	BranchWorker BranchWorkerFactory
	Config       config.OrchestrationConfig
	// CheckRunner runs orchestration.lats.check_command. Defaults to
	// subagent.DefaultAcceptanceRunner.
	CheckRunner subagent.AcceptanceRunner
	// Alert, when set, receives one line per detected file conflict (the
	// application writes it to the alert store).
	Alert func(message string)
}

// Service is one session's orchestration runtime. Safe for concurrent use.
type Service struct {
	opts   Options
	ctx    context.Context
	cancel context.CancelFunc

	mu    sync.Mutex
	races map[string]*race
	order []string
}

// New builds a Service and hooks conflict alerts onto the manager's tracker.
func New(opts Options) *Service {
	if opts.CheckRunner == nil {
		opts.CheckRunner = subagent.DefaultAcceptanceRunner
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{opts: opts, ctx: ctx, cancel: cancel, races: map[string]*race{}}
	if opts.Manager != nil {
		tracker := opts.Manager.FileState()
		tracker.SetConflictHistory(opts.Config.FileState.EffectiveHistory())
		if opts.Alert != nil && opts.Config.FileState.EffectiveAlerts() {
			alert := opts.Alert
			tracker.OnConflict(func(c subagent.FileConflict) {
				msg := ConflictMessage(c)
				go func() {
					defer func() { _ = recover() }()
					alert(msg)
				}()
			})
		}
	}
	return s
}

// Close cancels running races and contracts started through this service.
func (s *Service) Close() {
	s.cancel()
}

// ConflictMessage renders a conflict as one line for alerts and logs.
func ConflictMessage(c subagent.FileConflict) string {
	name := filepath.Base(c.Path)
	switch c.Kind {
	case subagent.ConflictChildWroteParentRead:
		return fmt.Sprintf("File conflict: sub-agent %s changed %s after the main agent read it (%s); re-read it before editing.", c.Writer, name, c.Path)
	case subagent.ConflictSiblingWrite:
		return fmt.Sprintf("File conflict: sub-agents %s and %s both wrote %s (%s); check which change survived.", c.Other, c.Writer, name, c.Path)
	}
	return fmt.Sprintf("File conflict (%s) on %s between %s and %s.", c.Kind, c.Path, c.Writer, c.Other)
}

// ── status ────────────────────────────────────────────────────────────

// Feature is one capability's availability.
type Feature struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason"`
}

// ContractInfo is one contract child as the desktop shows it.
type ContractInfo struct {
	ID      string                 `json:"id"`
	Goal    string                 `json:"goal"`
	Running bool                   `json:"running"`
	Status  *subagent.StatusReport `json:"status,omitempty"`
	Report  *subagent.FinalReport  `json:"report,omitempty"`
	Error   string                 `json:"error,omitempty"`
}

// FileStateView is the tracker's state for this session.
type FileStateView struct {
	Reads     int64                   `json:"reads"`
	Writes    int64                   `json:"writes"`
	Conflicts []subagent.FileConflict `json:"conflicts"`
}

// Status is the orchestration.status payload.
type Status struct {
	SessionID       string         `json:"session_id"`
	LATS            Feature        `json:"lats"`
	DefaultBranches int            `json:"default_branches"`
	MaxBranches     int            `json:"max_branches"`
	Contracts       Feature        `json:"contracts"`
	ContractItems   []ContractInfo `json:"contract_items"`
	FileState       FileStateView  `json:"file_state"`
	Races           []RaceSnapshot `json:"races"`
}

// LATSAvailability says whether races can run here and why not.
func (s *Service) LATSAvailability() Feature {
	switch {
	case s.opts.BranchWorker == nil:
		return Feature{false, "no child-agent builder is configured for this runtime"}
	case s.opts.Worktrees == nil:
		return Feature{false, fmt.Sprintf("LATS runs every branch in its own git worktree, and %s is not a git repository", s.opts.Workspace)}
	}
	return Feature{true, "each branch is a separate child agent (fs and patch tools) in its own git worktree; branches run in parallel"}
}

// ContractsAvailability says whether contract children can start.
func (s *Service) ContractsAvailability() Feature {
	if s.opts.Manager == nil || !s.opts.Manager.HasDriverFactory() {
		return Feature{false, "no contract driver factory is configured for this runtime"}
	}
	return Feature{true, "contract children run a fresh scope-enforced agent; acceptance checks decide completion"}
}

// FileState returns the conflict view.
func (s *Service) FileState() FileStateView {
	if s.opts.Manager == nil {
		return FileStateView{Conflicts: []subagent.FileConflict{}}
	}
	tracker := s.opts.Manager.FileState()
	reads, writes := tracker.Counts()
	return FileStateView{Reads: reads, Writes: writes, Conflicts: tracker.Conflicts()}
}

// Status snapshots everything for the desktop.
func (s *Service) Status() Status {
	st := Status{
		SessionID:       s.opts.SessionID,
		LATS:            s.LATSAvailability(),
		DefaultBranches: s.opts.Config.LATS.EffectiveDefaultBranches(),
		MaxBranches:     s.opts.Config.LATS.EffectiveMaxBranches(),
		Contracts:       s.ContractsAvailability(),
		ContractItems:   s.contracts(),
		FileState:       s.FileState(),
		Races:           s.raceSnapshots(),
	}
	return st
}

func (s *Service) contracts() []ContractInfo {
	out := []ContractInfo{}
	if s.opts.Manager == nil {
		return out
	}
	ids := s.opts.Manager.AutonomousList()
	sort.Strings(ids)
	for _, id := range ids {
		info := ContractInfo{ID: id}
		if st, ok := s.opts.Manager.AutonomousStatus(id); ok {
			info.Status = &st
		}
		rep, running, err := s.opts.Manager.AutonomousReport(id)
		info.Running = running
		info.Report = rep
		if err != nil {
			info.Error = err.Error()
		}
		info.Goal = s.opts.Manager.AutonomousGoal(id)
		out = append(out, info)
	}
	return out
}

// ── contracts ─────────────────────────────────────────────────────────

// StartContract spawns a contract child (scope-enforced agent, acceptance
// checks) through the manager's driver factory. It returns the contract ID;
// progress shows in Status().ContractItems.
func (s *Service) StartContract(c *subagent.Contract) (string, error) {
	if c == nil {
		return "", errors.New("orchestration: contract is required")
	}
	if avail := s.ContractsAvailability(); !avail.Available {
		return "", errors.New("orchestration: " + avail.Reason)
	}
	if strings.TrimSpace(c.ID) == "" {
		c.ID = "contract-" + uuid.NewString()[:8]
	}
	if c.ParentSession == "" {
		c.ParentSession = s.opts.SessionID
	}
	return s.opts.Manager.SpawnFromFactory(s.ctx, c, "")
}

// CancelContract stops a running contract child.
func (s *Service) CancelContract(id string) bool {
	if s.opts.Manager == nil {
		return false
	}
	return s.opts.Manager.AutonomousCancel(id)
}

var _ tools.LATSRacer = (*Service)(nil)

// now is replaced in tests.
var now = func() time.Time { return time.Now().UTC() }

package orchestration

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/lats"
	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/Sahaj-Tech-ltd/overkill/internal/worktree"
	"github.com/google/uuid"
)

// Branch states shown per branch.
const (
	BranchPending   = "pending"
	BranchRunning   = "running"
	BranchCompleted = "completed"
	BranchFailed    = "failed"
	BranchCancelled = "cancelled"
	BranchTimeout   = "timeout"
)

// Race states.
const (
	RaceRunning   = "running"
	RaceFinished  = "finished"
	RaceNoWinner  = "no_winner"
	RaceCancelled = "cancelled"
	RaceFailed    = "failed"
)

// CheckResult is the outcome of orchestration.lats.check_command in one
// branch's worktree.
type CheckResult struct {
	Command  string `json:"command"`
	Passed   bool   `json:"passed"`
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output,omitempty"`
	Error    string `json:"error,omitempty"`
}

// BranchState is one branch's live progress and outcome.
type BranchState struct {
	ID           string       `json:"id"`
	Approach     string       `json:"approach"`
	Status       string       `json:"status"`
	Score        float64      `json:"score"`
	Scored       bool         `json:"scored"`
	ToolCalls    int          `json:"tool_calls"`
	FilesWritten []string     `json:"files_written,omitempty"`
	LastTool     string       `json:"last_tool,omitempty"`
	Response     string       `json:"response,omitempty"`
	Error        string       `json:"error,omitempty"`
	Check        *CheckResult `json:"check,omitempty"`
	StartedAt    time.Time    `json:"started_at,omitempty"`
	EndedAt      time.Time    `json:"ended_at,omitempty"`
	Worktree     string       `json:"worktree,omitempty"`
	GitBranch    string       `json:"git_branch,omitempty"`
	DiffStat     string       `json:"diff_stat,omitempty"`
	Kept         bool         `json:"kept"`
	Merged       bool         `json:"merged"`
	Note         string       `json:"note,omitempty"`
	Winner       bool         `json:"winner"`
}

// RaceSnapshot is one race as orchestration.status and lats_race report it.
type RaceSnapshot struct {
	ID        string        `json:"id"`
	Task      string        `json:"task"`
	Status    string        `json:"status"`
	Winner    string        `json:"winner,omitempty"`
	Summary   string        `json:"summary,omitempty"`
	Error     string        `json:"error,omitempty"`
	StartedAt time.Time     `json:"started_at"`
	EndedAt   time.Time     `json:"ended_at,omitempty"`
	Branches  []BranchState `json:"branches"`
}

type race struct {
	mu       sync.Mutex
	snap     RaceSnapshot
	index    map[string]int // branch ID -> Branches index
	cancel   context.CancelFunc
	done     chan struct{}
	isoMu    sync.Mutex
	isolated map[string]*worktree.Isolation
}

func (r *race) update(branchID string, fn func(*BranchState)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i, ok := r.index[branchID]; ok {
		fn(&r.snap.Branches[i])
	}
}

func (r *race) snapshot() RaceSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.snap
	out.Branches = make([]BranchState, len(r.snap.Branches))
	for i, b := range r.snap.Branches {
		b.FilesWritten = append([]string(nil), b.FilesWritten...)
		if b.Check != nil {
			c := *b.Check
			b.Check = &c
		}
		out.Branches[i] = b
	}
	return out
}

// defaultApproaches seed branches when the caller names fewer approaches
// than branches. They only steer each child differently; nothing scores them.
var defaultApproaches = []string{
	"the most direct, minimal change that fully solves the task",
	"careful and thorough: read the relevant code first, then make a complete change",
	"a different design from the first one that comes to mind",
	"a robust change that also handles edge cases and errors",
}

func approachFor(i int, given []string) string {
	if i < len(given) && strings.TrimSpace(given[i]) != "" {
		return strings.TrimSpace(given[i])
	}
	j := i - len(given)
	if j < 0 {
		j = i
	}
	if j < len(defaultApproaches) {
		return defaultApproaches[j]
	}
	return fmt.Sprintf("independent attempt %d", i+1)
}

func branchGoal(task, approach string, n int) string {
	return fmt.Sprintf("Task:\n%s\n\nApproach for this attempt: %s.\n\nYou are one of %d independent attempts racing on the same task, each in its own copy of the repository. Make the change completely in your copy with the fs and patch tools, then reply with a short summary of what you changed and why.", task, approach, n)
}

// StartRace starts a LATS race in the background and returns its ID.
func (s *Service) StartRace(req tools.LATSRaceRequest) (string, error) {
	task := strings.TrimSpace(req.Task)
	if task == "" {
		return "", errors.New("lats: task is required")
	}
	if avail := s.LATSAvailability(); !avail.Available {
		return "", errors.New("lats: " + avail.Reason)
	}
	cfg := s.opts.Config.LATS
	n := req.Branches
	if n <= 0 {
		n = max(cfg.EffectiveDefaultBranches(), len(req.Approaches))
	}
	maxN := cfg.EffectiveMaxBranches()
	if n > maxN {
		n = maxN
	}
	if n < 2 {
		n = 2
	}
	id := "race-" + uuid.NewString()[:8]
	raceCtx, cancel := context.WithCancel(s.ctx)
	r := &race{index: map[string]int{}, cancel: cancel, done: make(chan struct{}), isolated: map[string]*worktree.Isolation{}}
	r.snap = RaceSnapshot{ID: id, Task: task, Status: RaceRunning, StartedAt: now()}
	branches := make([]lats.Branch, n)
	for i := 0; i < n; i++ {
		b := lats.Branch{ID: fmt.Sprintf("b%d", i+1), Approach: approachFor(i, req.Approaches)}
		branches[i] = b
		r.index[b.ID] = i
		r.snap.Branches = append(r.snap.Branches, BranchState{ID: b.ID, Approach: b.Approach, Status: BranchPending})
	}
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		cancel()
		return "", errors.New("lats: the session is closing")
	}
	s.races[id] = r
	s.order = append(s.order, id)
	s.mu.Unlock()
	go s.runRace(raceCtx, r, task, branches)
	return id, nil
}

// CancelRace stops every branch of a running race.
func (s *Service) CancelRace(id string) bool {
	s.mu.Lock()
	r := s.races[id]
	s.mu.Unlock()
	if r == nil {
		return false
	}
	r.cancel()
	return true
}

// RaceStatus implements tools.LATSRacer.
func (s *Service) RaceStatus(id string) (any, bool) {
	snap, ok := s.Race(id)
	return snap, ok
}

// Race returns one race's snapshot.
func (s *Service) Race(id string) (RaceSnapshot, bool) {
	s.mu.Lock()
	r := s.races[id]
	s.mu.Unlock()
	if r == nil {
		return RaceSnapshot{}, false
	}
	return r.snapshot(), true
}

// WaitRace implements tools.LATSRacer: it blocks until the race ends.
func (s *Service) WaitRace(ctx context.Context, id string) (any, error) {
	s.mu.Lock()
	r := s.races[id]
	s.mu.Unlock()
	if r == nil {
		return nil, fmt.Errorf("lats: no race %q", id)
	}
	select {
	case <-r.done:
		return r.snapshot(), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Service) raceSnapshots() []RaceSnapshot {
	s.mu.Lock()
	ids := append([]string(nil), s.order...)
	races := make([]*race, 0, len(ids))
	for _, id := range ids {
		races = append(races, s.races[id])
	}
	s.mu.Unlock()
	out := make([]RaceSnapshot, 0, len(races))
	for i := len(races) - 1; i >= 0; i-- { // newest first
		out = append(out, races[i].snapshot())
	}
	return out
}

type raceWorktrees struct {
	s    *Service
	r    *race
	race string
}

// Acquire gives each branch its own worktree. The worktree is finished (kept
// for the winner, discarded for losers) after scoring, not at branch end, so
// release is a no-op here.
func (p raceWorktrees) Acquire(branchID string) (string, func(), error) {
	iso, err := p.s.opts.Worktrees.Isolate("lats-" + p.race + "-" + branchID)
	if err != nil {
		return "", nil, err
	}
	p.r.isoMu.Lock()
	p.r.isolated[branchID] = iso
	p.r.isoMu.Unlock()
	p.r.update(branchID, func(b *BranchState) { b.Worktree = iso.Tree.Path; b.GitBranch = iso.Tree.Branch })
	return iso.Tree.Path, func() {}, nil
}

func (s *Service) runRace(ctx context.Context, r *race, task string, branches []lats.Branch) {
	defer close(r.done)
	defer r.cancel()
	cfg := s.opts.Config.LATS
	n := len(branches)
	runner := lats.RunnerFunc(func(ctx context.Context, b lats.Branch, workdir string) (string, string, error) {
		r.update(b.ID, func(st *BranchState) { st.Status = BranchRunning; st.StartedAt = now() })
		worker, err := s.opts.BranchWorker(workdir, subagent.RealWorkerConfig{
			Tools:    []string{"fs", "patch"},
			Goal:     branchGoal(task, b.Approach, n),
			Context:  "Your working directory is a fresh git worktree of the repository; every path is relative to it.",
			MaxSteps: cfg.EffectiveBranchMaxSteps(),
			Timeout:  cfg.EffectiveBranchTimeout(),
			TaskID:   "lats-" + r.snap.ID + "-" + b.ID,
			OnTool: func(e subagent.ToolEntry) {
				r.update(b.ID, func(st *BranchState) {
					st.ToolCalls++
					st.LastTool = e.Tool
					if e.Path != "" {
						st.LastTool += " " + filepath.Base(e.Path)
					}
				})
			},
		})
		if err != nil {
			return BranchFailed, "", err
		}
		res, runErr := worker.Run(ctx)
		response := ""
		if res != nil {
			response = res.Summary
			r.update(b.ID, func(st *BranchState) { st.FilesWritten = append([]string(nil), res.FilesWritten...) })
		}
		if runErr != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return BranchTimeout, response, runErr
			}
			return BranchFailed, response, runErr
		}
		return BranchCompleted, response, nil
	})
	scorer := lats.ScorerFunc(func(res *lats.BranchResult) float64 {
		score := lats.DefaultScorer{}.Score(res)
		var check *CheckResult
		if cmd := strings.TrimSpace(cfg.CheckCommand); cmd != "" && res.Outcome == BranchCompleted && res.WorkdirPath != "" {
			exit, stdout, stderr, err := s.opts.CheckRunner(ctx, cmd, cfg.EffectiveCheckTimeout(), res.WorkdirPath)
			check = &CheckResult{Command: cmd, ExitCode: exit, Passed: err == nil && exit == 0, Output: tail(stdout+stderr, 2000)}
			if err != nil {
				check.Error = err.Error()
			}
			if check.Passed {
				score += cfg.EffectiveCheckWeight()
			} else {
				// A failing check disqualifies the branch: it can neither
				// win nor trigger winner-cancel (both need a positive
				// score), whatever check_weight is.
				score = min(score-cfg.EffectiveCheckWeight(), 0)
			}
		}
		r.update(res.Branch.ID, func(st *BranchState) {
			st.Status = res.Outcome
			st.Score = score
			st.Scored = true
			st.Response = tail(res.Response, 4000)
			st.EndedAt = now()
			st.Check = check
			if res.Err != nil {
				st.Error = res.Err.Error()
			}
		})
		return score
	})
	results, raceErr := lats.Race(ctx, branches, runner, scorer, lats.Options{
		MaxBranches:       n,
		PerBranchTimeout:  cfg.EffectiveBranchTimeout(),
		CancelLosersOnWin: cfg.EffectiveCancelLosersOnWin(),
	}, raceWorktrees{s: s, r: r, race: r.snap.ID})

	winner := ""
	if len(results) > 0 && results[0].Outcome == BranchCompleted && results[0].Score > 0 && ctx.Err() == nil {
		winner = results[0].Branch.ID
	}
	// Branches cancelled by winner-cancel report "cancelled" from lats.Race;
	// make sure every result's final state is recorded (a runner error before
	// scoring, e.g. a worktree failure, never reached the scorer).
	for _, res := range results {
		res := res
		r.update(res.Branch.ID, func(st *BranchState) {
			if !st.Scored {
				st.Status = res.Outcome
				st.Score = res.Score
				st.EndedAt = now()
				if res.Err != nil {
					st.Error = res.Err.Error()
				}
			} else if res.Outcome == BranchCancelled {
				st.Status = BranchCancelled
			}
			st.Winner = res.Branch.ID == winner
		})
	}
	s.finishWorktrees(r, task, winner)

	r.mu.Lock()
	r.snap.EndedAt = now()
	r.snap.Winner = winner
	switch {
	case winner != "":
		r.snap.Status = RaceFinished
	case errors.Is(ctx.Err(), context.Canceled):
		r.snap.Status = RaceCancelled
	case raceErr != nil:
		r.snap.Status = RaceFailed
		r.snap.Error = raceErr.Error()
	default:
		r.snap.Status = RaceNoWinner
	}
	r.snap.Summary = lats.FormatWinnerSummary(results)
	if winner == "" && r.snap.Summary != "" {
		r.snap.Summary = "no branch passed; " + r.snap.Summary
	}
	r.mu.Unlock()
}

// finishWorktrees commits the winner's work on its branch (merging it when
// orchestration.lats.merge_winner is on) and discards the losers' worktrees
// and branches unless orchestration.lats.keep_losers is on.
func (s *Service) finishWorktrees(r *race, task, winner string) {
	cfg := s.opts.Config.LATS
	r.isoMu.Lock()
	ids := make([]string, 0, len(r.isolated))
	for id := range r.isolated {
		ids = append(ids, id)
	}
	isolated := r.isolated
	r.isoMu.Unlock()
	sort.Strings(ids)
	for _, id := range ids {
		iso := isolated[id]
		won := id == winner
		opts := worktree.FinishOptions{Message: commitMessage(task, r.snap.ID, id), Failed: !won, Merge: won && cfg.MergeWinner, Keep: !won && cfg.KeepLosers}
		out, err := iso.Finish(context.Background(), opts)
		if err != nil {
			log.Printf("lats: finish %s/%s: %v", r.snap.ID, id, err)
		}
		r.update(id, func(st *BranchState) {
			if out != nil {
				st.Worktree = out.Worktree
				st.GitBranch = out.Branch
				st.DiffStat = out.DiffStat
				st.Kept = out.BranchKept
				st.Merged = out.Merged
				st.Note = out.Note
			}
			if err != nil {
				st.Note = strings.TrimPrefix(st.Note+"; "+err.Error(), "; ")
			}
		})
	}
}

func commitMessage(task, raceID, branchID string) string {
	line := strings.TrimSpace(task)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	if len(line) > 60 {
		line = line[:60]
	}
	return fmt.Sprintf("overkill lats: %s\n\nWinning branch %s of race %s.", line, branchID, raceID)
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

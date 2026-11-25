package worktree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Isolation is one delegated task running in its own managed worktree on its
// own branch. Finish commits whatever the task wrote, summarises the diff
// against the starting commit, and then merges, keeps or discards the branch.
type Isolation struct {
	m    *Manager
	Tree *ManagedTree
	// Base is the commit the branch started from.
	Base string
}

// FileChange is one path in an isolated branch's diff.
type FileChange struct {
	Path    string `json:"path"`
	Status  string `json:"status"` // A, M, D, R…
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
}

// FinishOptions decides what happens to the branch.
type FinishOptions struct {
	// Message is the commit message for the task's changes.
	Message string
	// Failed marks the task as unsuccessful. A failed task is never merged.
	Failed bool
	// Merge merges the branch into the main checkout's current branch when
	// the task succeeded and the merge is clean.
	Merge bool
	// Keep leaves a failed task's worktree and branch exactly as they are.
	// Without it a failed task's worktree and branch are deleted.
	Keep bool
}

// Outcome reports what Finish did.
type Outcome struct {
	Task      string       `json:"task"`
	Branch    string       `json:"branch"`
	Base      string       `json:"base"`
	Head      string       `json:"head,omitempty"`
	Worktree  string       `json:"worktree,omitempty"` // set while the checkout still exists
	Files     []FileChange `json:"files,omitempty"`
	DiffStat  string       `json:"diff_stat,omitempty"`
	Committed bool         `json:"committed"`
	Merged    bool         `json:"merged"`
	Conflict  bool         `json:"conflict"`
	// BranchKept is true when the branch still exists afterwards.
	BranchKept bool `json:"branch_kept"`
	// Discarded is true when a failed task's worktree and branch were deleted.
	Discarded bool   `json:"discarded"`
	Note      string `json:"note,omitempty"`
}

// DelegateBranchPrefix names branches created by Isolate.
const DelegateBranchPrefix = "overkill/delegate/"

// Isolate allocates a fresh worktree and branch for task. The branch is
// created from the main checkout's HEAD and must not already exist.
func (m *Manager) Isolate(task string) (*Isolation, error) {
	if err := validateTask(task); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(task))
	name := sanitizeBranch(task)
	if len(name) > 48 {
		name = name[:48]
	}
	branch := DelegateBranchPrefix + name + "-" + hex.EncodeToString(sum[:4])
	if _, err := runGit(m.repoDir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		return nil, fmt.Errorf("worktree: branch %s already exists; pick another task id", branch)
	}
	mt, err := m.Acquire(task, AcquireOptions{Branch: branch})
	if err != nil {
		return nil, err
	}
	base, err := runGit(mt.Path, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("worktree: read base commit (worktree retained at %s): %w", mt.Path, err)
	}
	return &Isolation{m: m, Tree: mt, Base: strings.TrimSpace(base)}, nil
}

// Finish commits the task's work and applies opts. It returns an Outcome
// even alongside an error so callers can tell the user where things are.
func (iso *Isolation) Finish(ctx context.Context, opts FinishOptions) (*Outcome, error) {
	m := iso.m
	mt := iso.Tree
	out := &Outcome{Task: mt.TaskID, Branch: mt.Branch, Base: iso.Base, Worktree: mt.Path, BranchKept: true}
	m.mu.Lock()
	defer m.mu.Unlock()
	unlock, err := m.guard()
	if err != nil {
		return out, err
	}
	defer unlock()
	if err := m.verify(mt); err != nil {
		out.Note = "worktree ownership could not be verified; left untouched"
		return out, err
	}

	if opts.Failed && opts.Keep {
		out.Note = "task failed; worktree and branch kept for inspection"
		if head, err := runGitContext(ctx, mt.Path, "rev-parse", "HEAD"); err == nil {
			out.Head = strings.TrimSpace(head)
		}
		return out, nil
	}
	if opts.Failed {
		if err := m.discard(mt); err != nil {
			out.Note = "task failed; cleanup did not finish"
			return out, err
		}
		out.Worktree, out.BranchKept, out.Discarded = "", false, true
		out.Note = "task failed; worktree and branch deleted"
		return out, nil
	}

	committed, err := commitAll(ctx, mt.Path, opts.Message)
	if err != nil {
		out.Note = "could not commit the task's changes; worktree kept"
		return out, err
	}
	out.Committed = committed
	head, err := runGitContext(ctx, mt.Path, "rev-parse", "HEAD")
	if err != nil {
		return out, err
	}
	out.Head = strings.TrimSpace(head)
	if out.Head == iso.Base {
		// Nothing to keep: drop the checkout and the empty branch.
		if err := m.remove(mt, ReleaseOptions{}); err != nil {
			out.Note = "no changes; worktree could not be removed: " + err.Error()
			return out, nil
		}
		out.Worktree = ""
		if _, err := runGitContext(ctx, m.repoDir, "branch", "-D", "--", mt.Branch); err == nil {
			out.BranchKept = false
		}
		out.Note = "no changes"
		return out, nil
	}
	out.Files, out.DiffStat = diffSummary(ctx, mt.Path, iso.Base, out.Head)

	if err := m.remove(mt, ReleaseOptions{}); err != nil {
		// Ignored build output and the like: the commit is safe on the
		// branch, but the checkout is preserved rather than force-deleted.
		out.Note = "worktree kept: " + err.Error()
	} else {
		out.Worktree = ""
	}

	if !opts.Merge {
		out.Note = joinNote(out.Note, "branch "+mt.Branch+" kept for review")
		return out, nil
	}
	merged, conflict, note, err := mergeBranch(ctx, m.repoDir, mt.Branch)
	out.Merged, out.Conflict = merged, conflict
	out.Note = joinNote(out.Note, note)
	if err != nil {
		return out, err
	}
	if merged && out.Worktree == "" {
		if _, err := runGitContext(ctx, m.repoDir, "branch", "-d", "--", mt.Branch); err == nil {
			out.BranchKept = false
		}
	}
	return out, nil
}

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "; " + b
}

// discard force-removes a verified allocation and deletes its branch. Only
// used for failed tasks whose caller asked for cleanup.
func (m *Manager) discard(mt *ManagedTree) error {
	trees, err := List(m.repoDir)
	if err != nil {
		return err
	}
	for _, tree := range trees {
		if tree.Path == mt.Path && tree.Locked {
			if mt.LockReason == "" || tree.LockReason != mt.LockReason {
				return errors.New("worktree manager: checkout has an external Git lock; preserving it")
			}
			if err := Unlock(m.repoDir, mt.Path); err != nil {
				return err
			}
		}
	}
	if err := RemoveForce(m.repoDir, mt.Path); err != nil {
		return err
	}
	if err := os.Remove(m.record(mt.TaskID)); err != nil && !os.IsNotExist(err) {
		return err
	}
	delete(m.active, mt.TaskID)
	if _, err := runGit(m.repoDir, "branch", "-D", "--", mt.Branch); err != nil {
		return fmt.Errorf("worktree removed; branch %s not deleted: %w", mt.Branch, err)
	}
	return nil
}

// identityArgs supplies a fallback committer when the repository has none
// configured, so delegated work is never lost to "please tell me who you are".
func identityArgs(ctx context.Context, dir string) []string {
	var args []string
	if out, err := runGitContext(ctx, dir, "config", "user.email"); err != nil || strings.TrimSpace(out) == "" {
		args = append(args, "-c", "user.email=overkill@localhost")
	}
	if out, err := runGitContext(ctx, dir, "config", "user.name"); err != nil || strings.TrimSpace(out) == "" {
		args = append(args, "-c", "user.name=Overkill")
	}
	return args
}

func commitAll(ctx context.Context, dir, message string) (bool, error) {
	if _, err := runGitContext(ctx, dir, "add", "-A"); err != nil {
		return false, err
	}
	status, err := runGitContext(ctx, dir, "status", "--porcelain=v1")
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(status) == "" {
		return false, nil
	}
	if strings.TrimSpace(message) == "" {
		message = "overkill: delegated task"
	}
	args := append(identityArgs(ctx, dir), "commit", "-q", "-m", message)
	if _, err := runGitContext(ctx, dir, args...); err != nil {
		return false, err
	}
	return true, nil
}

func diffSummary(ctx context.Context, dir, base, head string) ([]FileChange, string) {
	byPath := map[string]*FileChange{}
	var order []string
	if out, err := runGitContext(ctx, dir, "diff", "--name-status", "-z", base, head); err == nil {
		fields := strings.Split(out, "\x00")
		for i := 0; i < len(fields); i++ {
			status := fields[i]
			if status == "" {
				continue
			}
			n := 1
			if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
				n = 2
			}
			if i+n >= len(fields) {
				break
			}
			p := fields[i+n]
			i += n
			if byPath[p] == nil {
				byPath[p] = &FileChange{Path: p, Status: status[:1]}
				order = append(order, p)
			}
		}
	}
	if out, err := runGitContext(ctx, dir, "diff", "--numstat", base, head); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			parts := strings.SplitN(line, "\t", 3)
			if len(parts) != 3 {
				continue
			}
			p := parts[2]
			if i := strings.Index(p, " => "); i >= 0 {
				p = p[i+4:]
			}
			if fc := byPath[p]; fc != nil {
				fc.Added, _ = strconv.Atoi(parts[0])
				fc.Deleted, _ = strconv.Atoi(parts[1])
			}
		}
	}
	files := make([]FileChange, 0, len(order))
	for _, p := range order {
		files = append(files, *byPath[p])
	}
	stat, _ := runGitContext(ctx, dir, "diff", "--stat", base, head)
	return files, strings.TrimRight(stat, "\n")
}

// mergeBranch merges branch into the main checkout's current branch. It
// refuses when tracked files there have uncommitted changes and aborts on
// conflict, leaving the branch for the user.
func mergeBranch(ctx context.Context, repo, branch string) (merged, conflict bool, note string, err error) {
	status, err := runGitContext(ctx, repo, "status", "--porcelain=v1", "--untracked-files=no")
	if err != nil {
		return false, false, "", err
	}
	if strings.TrimSpace(status) != "" {
		return false, false, "not merged: the main checkout has uncommitted changes; branch " + branch + " left for a manual merge", nil
	}
	args := append(identityArgs(ctx, repo), "merge", "--no-ff", "--no-edit", "-m", "Merge "+branch, "--", branch)
	if _, mergeErr := runGitContext(ctx, repo, args...); mergeErr != nil {
		if _, err := runGitContext(ctx, repo, "rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
			if _, abortErr := runGitContext(ctx, repo, "merge", "--abort"); abortErr != nil {
				return false, true, "merge conflict and `git merge --abort` failed; resolve the main checkout by hand", abortErr
			}
			return false, true, "not merged: conflicts with the current branch; branch " + branch + " left for a manual merge", nil
		}
		return false, false, "not merged: " + firstLine(mergeErr.Error()) + "; branch " + branch + " left for a manual merge", nil
	}
	return true, false, "merged into the current branch", nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// RepoRoot returns the top-level directory of the git checkout containing dir.
func RepoRoot(dir string) (string, error) {
	out, err := runGit(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("worktree: %s is not inside a git repository", dir)
	}
	return filepath.FromSlash(strings.TrimSpace(out)), nil
}

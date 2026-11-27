package gitinsight

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// BranchReport describes the current branch against its base: what an
// "explain this branch" answer or a PR description needs.
type BranchReport struct {
	// Branch is the checked-out branch, empty when HEAD is detached.
	Branch   string `json:"branch"`
	Detached bool   `json:"detached,omitempty"`
	Head     string `json:"head"`
	// Upstream is the branch's configured upstream, if any.
	Upstream  string `json:"upstream,omitempty"`
	Base      string `json:"base"`
	MergeBase string `json:"merge_base"`
	// Ahead and Behind count commits on HEAD and not on base, and the reverse.
	Ahead  int `json:"ahead"`
	Behind int `json:"behind"`
	// Commits are the commits ahead of base, newest first.
	Commits          []Commit     `json:"commits"`
	CommitsTruncated bool         `json:"commits_truncated,omitempty"`
	Files            []FileChange `json:"files"`
	Additions        int          `json:"additions"`
	Deletions        int          `json:"deletions"`
	// Diff is the committed change from the merge base to HEAD.
	Diff          string `json:"diff,omitempty"`
	DiffTruncated bool   `json:"diff_truncated,omitempty"`
	// Dirty is true when the working tree has uncommitted changes, which are
	// not part of Diff; UncommittedFiles lists them (at most 200).
	Dirty            bool     `json:"dirty"`
	UncommittedFiles []string `json:"uncommitted_files,omitempty"`
}

// BranchOptions tunes BranchSummaryWith.
type BranchOptions struct {
	// Base is the branch to compare with. Empty picks origin's default
	// branch (origin/HEAD), then main, master, origin/main, origin/master.
	Base string
	// MaxCommits caps Commits (default 100, max 500).
	MaxCommits int
	// MaxDiffBytes caps Diff: 0 means DefaultPatchBytes, negative omits it.
	MaxDiffBytes int
}

const maxUncommittedFiles = 200

// BranchSummary compares the current branch with base (see BranchOptions.Base).
func BranchSummary(ctx context.Context, repo, base string) (*BranchReport, error) {
	return BranchSummaryWith(ctx, repo, BranchOptions{Base: base})
}

// BranchSummaryWith is BranchSummary with size controls.
func BranchSummaryWith(ctx context.Context, repo string, opts BranchOptions) (*BranchReport, error) {
	if err := ValidateRef(opts.Base); err != nil {
		return nil, err
	}
	if strings.Contains(opts.Base, "..") {
		return nil, fmt.Errorf("%w: base must be a branch or commit, not a range", ErrInvalidArgument)
	}
	maxCommits := opts.MaxCommits
	if maxCommits <= 0 {
		maxCommits = 100
	}
	if maxCommits > MaxLogLimit {
		maxCommits = MaxLogLimit
	}
	r := &BranchReport{Commits: []Commit{}, Files: []FileChange{}}
	head, err := resolveCommit(ctx, repo, "HEAD")
	if err != nil {
		return nil, fmt.Errorf("gitinsight: no commits on HEAD: %w", err)
	}
	r.Head = head
	if name, err := gitText(ctx, repo, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil && name != "" {
		r.Branch = name
		if up, err := gitText(ctx, repo, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}"); err == nil {
			r.Upstream = up
		}
	} else {
		r.Detached = true
	}

	base := opts.Base
	if base == "" {
		if base, err = defaultBase(ctx, repo); err != nil {
			return nil, err
		}
	} else if _, err := resolveCommit(ctx, repo, base); err != nil {
		return nil, fmt.Errorf("gitinsight: base %q not found", base)
	}
	r.Base = base

	mb, err := gitText(ctx, repo, "merge-base", base, "HEAD")
	if err != nil || mb == "" {
		return nil, fmt.Errorf("gitinsight: %s and HEAD have no common ancestor", base)
	}
	r.MergeBase = mb

	counts, err := gitText(ctx, repo, "rev-list", "--left-right", "--count", base+"...HEAD", "--")
	if err != nil {
		return nil, err
	}
	if f := strings.Fields(counts); len(f) == 2 {
		r.Behind, _ = strconv.Atoi(f[0])
		r.Ahead, _ = strconv.Atoi(f[1])
	}

	if r.Ahead > 0 {
		if r.Commits, err = Log(ctx, repo, LogOptions{Ref: base + "..HEAD", Limit: maxCommits}); err != nil {
			return nil, err
		}
		r.CommitsTruncated = r.Ahead > len(r.Commits)
	}

	diffBase := []string{"diff", "-M", "--no-color", "--no-ext-diff", "--no-textconv"}
	if r.Files, err = changedFiles(ctx, repo, diffBase, []string{mb, "HEAD", "--"}); err != nil {
		return nil, err
	}
	for _, f := range r.Files {
		r.Additions += f.Additions
		r.Deletions += f.Deletions
	}
	if limit, none := patchLimit(opts.MaxDiffBytes); !none && len(r.Files) > 0 {
		args := append(append([]string{}, diffBase...), mb, "HEAD", "--")
		if r.Diff, r.DiffTruncated, err = cappedText(ctx, repo, limit, args...); err != nil {
			return nil, err
		}
	}

	if out, _, err := runGit(ctx, repo, 1<<20, "status", "--porcelain=v1", "-z", "--untracked-files=normal"); err == nil {
		r.UncommittedFiles = parseStatusZ(string(out), maxUncommittedFiles)
		r.Dirty = len(r.UncommittedFiles) > 0
	}
	return r, nil
}

// defaultBase finds the branch a feature branch most likely forked from.
func defaultBase(ctx context.Context, repo string) (string, error) {
	if ref, err := gitText(ctx, repo, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil && ref != "" {
		if _, err := resolveCommit(ctx, repo, ref); err == nil {
			return ref, nil
		}
	}
	for _, c := range []string{"main", "master", "origin/main", "origin/master"} {
		if _, err := resolveCommit(ctx, repo, c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("gitinsight: no base branch found (tried origin/HEAD, main, master); pass a base")
}

// parseStatusZ returns the paths in `git status --porcelain=v1 -z` output.
func parseStatusZ(out string, max int) []string {
	var paths []string
	toks := strings.Split(out, "\x00")
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if len(t) < 4 {
			continue
		}
		paths = append(paths, t[3:])
		if t[0] == 'R' || t[0] == 'C' {
			i++ // the original name follows a rename or copy
		}
		if len(paths) >= max {
			break
		}
	}
	return paths
}

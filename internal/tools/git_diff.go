package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// GitDiffOptions selects what GitDiff compares.
type GitDiffOptions struct {
	// Base compares the working tree (staged and unstaged changes) against
	// this commit-ish, e.g. "HEAD". Empty compares the working tree with the
	// index, as plain `git diff` does. In a repository with no commits yet a
	// Base of "HEAD" falls back to the staged changes.
	Base string
	// Staged shows staged changes only (--staged). Ignored when Base is set.
	Staged bool
	// Paths limits the diff to these paths (relative to the workspace).
	Paths []string
	// IncludeUntracked appends untracked files as new-file diffs.
	IncludeUntracked bool
	// MaxBytes truncates the text; zero means no limit.
	MaxBytes int
}

// GitDiffResult is the diff text plus what it covered.
type GitDiffResult struct {
	Root      string   // repository top level
	Compared  string   // human-readable description of the comparison
	Text      string   // unified diff (git's own format)
	Truncated bool     // Text was cut at MaxBytes
	Untracked []string // untracked files in scope (included in Text when IncludeUntracked)
	Skipped   []string // untracked files left out because of MaxBytes
}

// gitDiffArgs builds the `git diff` argument list shared by the git tool's
// diff action and GitDiff.
func gitDiffArgs(base string, staged, stat bool, paths []string) ([]string, error) {
	args := []string{"diff", "--no-color"}
	if stat {
		args = append(args, "--stat")
	}
	switch {
	case base != "":
		if strings.HasPrefix(base, "-") {
			return nil, fmt.Errorf("git diff: base must not start with -: %q", base)
		}
		args = append(args, base)
	case staged:
		args = append(args, "--staged")
	}
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, paths...)
	}
	return args, nil
}

// runGitDirect runs git without a shell. Exit code 1 is reported through ok
// so callers can accept `git diff --no-index`, which exits 1 on differences.
func runGitDirect(ctx context.Context, dir string, args ...string) (stdout string, code int, err error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	runErr := cmd.Run()
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			return out.String(), exitErr.ExitCode(), fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(errBuf.String()))
		}
		return "", -1, fmt.Errorf("git %s: %w", args[0], runErr)
	}
	return out.String(), 0, nil
}

// GitDiff returns the unified diff for dir's repository. It runs git
// directly (no shell), so it works the same on Windows, macOS and Linux.
func GitDiff(ctx context.Context, dir string, opts GitDiffOptions) (*GitDiffResult, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("git diff: no workspace folder")
	}
	for _, p := range opts.Paths {
		if strings.HasPrefix(p, "-") {
			return nil, fmt.Errorf("git diff: path must not start with -: %q", p)
		}
	}
	top, _, err := runGitDirect(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("%s is not inside a Git repository", dir)
	}
	res := &GitDiffResult{Root: filepath.Clean(strings.TrimSpace(top))}

	base, staged := opts.Base, opts.Staged
	res.Compared = "working tree vs index"
	if staged {
		res.Compared = "staged changes vs HEAD"
	}
	if base != "" {
		if strings.HasPrefix(base, "-") {
			return nil, fmt.Errorf("git diff: base must not start with -: %q", base)
		}
		if _, _, verr := runGitDirect(ctx, dir, "rev-parse", "--verify", "--quiet", base+"^{commit}"); verr != nil {
			if base != "HEAD" {
				return nil, fmt.Errorf("git diff: unknown revision %q", base)
			}
			// No commits yet: everything staged is the change set.
			base, staged = "", true
			res.Compared = "staged changes (no commits yet)"
		} else {
			res.Compared = "working tree vs " + base
		}
	}
	args, err := gitDiffArgs(base, staged, false, opts.Paths)
	if err != nil {
		return nil, err
	}
	text, _, err := runGitDirect(ctx, dir, args...)
	if err != nil {
		return nil, err
	}

	statusArgs := []string{"status", "--porcelain=v1", "-z", "--untracked-files=all"}
	if len(opts.Paths) > 0 {
		statusArgs = append(statusArgs, "--")
		statusArgs = append(statusArgs, opts.Paths...)
	}
	if status, _, serr := runGitDirect(ctx, dir, statusArgs...); serr == nil {
		for _, entry := range strings.Split(status, "\x00") {
			if strings.HasPrefix(entry, "?? ") {
				res.Untracked = append(res.Untracked, entry[3:])
			}
		}
	}

	limit := opts.MaxBytes
	over := func(extra int) bool { return limit > 0 && len(text)+extra > limit }
	if opts.IncludeUntracked {
		for _, rel := range res.Untracked {
			if over(0) {
				res.Skipped = append(res.Skipped, rel)
				continue
			}
			// Status paths are relative to the repository root.
			added, code, derr := runGitDirect(ctx, res.Root, "diff", "--no-color", "--no-index", "--", os.DevNull, rel)
			if derr != nil && code != 1 {
				res.Skipped = append(res.Skipped, rel)
				continue
			}
			// Name the null device side the way git does for new files.
			added = strings.Replace(added, "a/"+filepath.ToSlash(os.DevNull), "a/"+rel, 1)
			if over(len(added)) {
				res.Skipped = append(res.Skipped, rel)
				continue
			}
			text += added
		}
	}
	if limit > 0 && len(text) > limit {
		cut := limit
		// Do not split a multi-byte character.
		for cut > 0 && cut < len(text) && text[cut]&0xC0 == 0x80 {
			cut--
		}
		text = text[:cut]
		res.Truncated = true
	}
	res.Text = text
	return res, nil
}

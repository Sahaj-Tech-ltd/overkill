package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gitinsight"
)

// Read-only git insight tools built on internal/gitinsight. They answer
// history questions (who changed this, when, in which PR, what does this
// branch do) without the agent parsing raw git output, and are offered to
// Claude Code and Codex through `overkill tools-mcp`.

const maxToolBodyBytes = 2000

func decodeGitInsightInput(name string, input json.RawMessage, v any) error {
	if len(input) == 0 || string(input) == "null" {
		return nil
	}
	if err := json.Unmarshal(input, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func requireGitInsightRepo(name, repo string) error {
	if strings.TrimSpace(repo) == "" {
		return fmt.Errorf("%s: no workspace", name)
	}
	return nil
}

// gitInsightReadOnly is embedded by every tool here: they never write, so
// they may run in parallel and be cancelled at any time.
type gitInsightReadOnly struct{}

func (gitInsightReadOnly) IsConcurrencySafe(json.RawMessage) bool { return true }
func (gitInsightReadOnly) InterruptBehavior() InterruptBehavior   { return InterruptCancel }

func trimCommitBodies(commits []gitinsight.Commit) {
	for i := range commits {
		if b, cut := truncateGitInsightText(commits[i].Body, maxToolBodyBytes); cut {
			commits[i].Body = b + "\n[...]"
		}
	}
}

func truncateGitInsightText(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	s = s[:max]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s, true
}

// ── git_history ──────────────────────────────────────────────────────

// GitHistoryTool lists commits for the repository, a path, or a line range.
type GitHistoryTool struct {
	gitInsightReadOnly
	repo string
}

func NewGitHistoryTool(repo string) *GitHistoryTool { return &GitHistoryTool{repo: repo} }
func (t *GitHistoryTool) Name() string              { return "git_history" }

func (t *GitHistoryTool) Description() string {
	return "Read-only commit history, newest first, as structured JSON (hash, author, date, subject, body, refs, PR number parsed from the subject). " +
		"Use it to answer 'when and why did this change?': pass path for a file or directory's history (follow:true to continue across renames), " +
		"path with start_line/end_line for the history of specific lines (like git log -L), and author/grep/since/ref to filter. " +
		"Prefer this over running git log in a shell."
}

var gitHistorySchema = json.RawMessage(`{"type":"object","properties":{` +
	`"path":{"type":"string","maxLength":4096,"description":"Repository-relative file or directory. Omit for the whole repository."},` +
	`"ref":{"type":"string","maxLength":256,"description":"Branch, tag, commit or range (a..b) to start from. Default HEAD."},` +
	`"limit":{"type":"integer","minimum":1,"maximum":500,"description":"Maximum commits. Default 30."},` +
	`"author":{"type":"string","maxLength":256,"description":"Only commits whose author name or email matches (case-insensitive regex)."},` +
	`"grep":{"type":"string","maxLength":256,"description":"Only commits whose message matches (case-insensitive regex)."},` +
	`"since":{"type":"string","maxLength":256,"description":"Only commits after this date, e.g. 2026-01-31 or '2 weeks ago'."},` +
	`"start_line":{"type":"integer","minimum":1,"description":"First line (1-based) of a line range; requires path."},` +
	`"end_line":{"type":"integer","minimum":1,"description":"Last line (inclusive) of a line range. Default start_line."},` +
	`"follow":{"type":"boolean","description":"Follow a single file across renames."}` +
	`},"additionalProperties":false}`)

func (t *GitHistoryTool) Schema() json.RawMessage { return gitHistorySchema }

type gitHistoryInput struct {
	Path      string `json:"path"`
	Ref       string `json:"ref"`
	Limit     int    `json:"limit"`
	Author    string `json:"author"`
	Grep      string `json:"grep"`
	Since     string `json:"since"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Follow    bool   `json:"follow"`
}

func (t *GitHistoryTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in gitHistoryInput
	if err := decodeGitInsightInput(t.Name(), input, &in); err != nil {
		return nil, err
	}
	if err := requireGitInsightRepo(t.Name(), t.repo); err != nil {
		return nil, err
	}
	commits, err := gitinsight.Log(ctx, t.repo, gitinsight.LogOptions{
		Path: in.Path, Ref: in.Ref, Limit: in.Limit, Author: in.Author, Grep: in.Grep,
		Since: in.Since, StartLine: in.StartLine, EndLine: in.EndLine, Follow: in.Follow,
	})
	if err != nil {
		return nil, fmt.Errorf("git_history: %w", err)
	}
	trimCommitBodies(commits)
	return json.Marshal(map[string]any{"count": len(commits), "commits": commits})
}

// ── git_blame ────────────────────────────────────────────────────────

// GitBlameTool reports who last changed each line of a file.
type GitBlameTool struct {
	gitInsightReadOnly
	repo string
}

func NewGitBlameTool(repo string) *GitBlameTool { return &GitBlameTool{repo: repo} }
func (t *GitBlameTool) Name() string            { return "git_blame" }

func (t *GitBlameTool) Description() string {
	return "Read-only blame: which commit, author, date and PR last changed each line of a file, grouped into hunks of consecutive lines from the same commit, with the line text. " +
		"Use it to answer 'why is this line like this?' before changing code you did not write; then call git_show_commit on a hash for the full change. " +
		"Pass start_line/end_line to blame only part of a large file. Lines edited but not committed are marked uncommitted."
}

var gitBlameSchema = json.RawMessage(`{"type":"object","properties":{` +
	`"path":{"type":"string","maxLength":4096,"description":"Repository-relative file path."},` +
	`"start_line":{"type":"integer","minimum":1,"description":"First line (1-based). Default 1."},` +
	`"end_line":{"type":"integer","minimum":1,"description":"Last line (inclusive). Default end of file."},` +
	`"rev":{"type":"string","maxLength":256,"description":"Blame the file as of this commit or branch. Default: the working tree."}` +
	`},"required":["path"],"additionalProperties":false}`)

func (t *GitBlameTool) Schema() json.RawMessage { return gitBlameSchema }

type gitBlameInput struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Rev       string `json:"rev"`
}

func (t *GitBlameTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in gitBlameInput
	if err := decodeGitInsightInput(t.Name(), input, &in); err != nil {
		return nil, err
	}
	if err := requireGitInsightRepo(t.Name(), t.repo); err != nil {
		return nil, err
	}
	if in.Path == "" {
		return nil, fmt.Errorf("git_blame: path required")
	}
	lines, err := gitinsight.Blame(ctx, t.repo, in.Path, in.StartLine, in.EndLine, in.Rev)
	if err != nil {
		return nil, fmt.Errorf("git_blame: %w", err)
	}
	return json.Marshal(map[string]any{"path": in.Path, "rev": in.Rev, "lines": len(lines), "hunks": gitinsight.GroupBlame(lines)})
}

// ── git_show_commit ──────────────────────────────────────────────────

// GitShowCommitTool returns one commit with its files and patch.
type GitShowCommitTool struct {
	gitInsightReadOnly
	repo string
}

func NewGitShowCommitTool(repo string) *GitShowCommitTool { return &GitShowCommitTool{repo: repo} }
func (t *GitShowCommitTool) Name() string                 { return "git_show_commit" }

func (t *GitShowCommitTool) Description() string {
	return "Read-only details of one commit: message, author, date, PR number, every changed file with status (A/M/D/R) and line counts, and the patch capped at max_patch_bytes. " +
		"Use it after git_history or git_blame to see exactly what a commit changed and why. Merge commits are shown against their first parent."
}

var gitShowCommitSchema = json.RawMessage(`{"type":"object","properties":{` +
	`"rev":{"type":"string","maxLength":256,"description":"Commit hash (full or short), branch or tag. Default HEAD."},` +
	`"max_patch_bytes":{"type":"integer","minimum":0,"maximum":200000,"description":"Cap on the patch text. 0 omits the patch. Default 20000."}` +
	`},"additionalProperties":false}`)

func (t *GitShowCommitTool) Schema() json.RawMessage { return gitShowCommitSchema }

type gitShowCommitInput struct {
	Rev           string `json:"rev"`
	MaxPatchBytes *int   `json:"max_patch_bytes"`
}

func (t *GitShowCommitTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in gitShowCommitInput
	if err := decodeGitInsightInput(t.Name(), input, &in); err != nil {
		return nil, err
	}
	if err := requireGitInsightRepo(t.Name(), t.repo); err != nil {
		return nil, err
	}
	limit, err := gitInsightByteCap("git_show_commit", "max_patch_bytes", in.MaxPatchBytes)
	if err != nil {
		return nil, err
	}
	d, err := gitinsight.Show(ctx, t.repo, in.Rev, limit)
	if err != nil {
		return nil, fmt.Errorf("git_show_commit: %w", err)
	}
	return json.Marshal(d)
}

const (
	defaultToolPatchBytes = 20000
	maxToolPatchBytes     = 200000
)

// gitInsightByteCap maps the optional tool input to gitinsight's convention:
// nil → default, 0 → omit (-1), else the value.
func gitInsightByteCap(tool, field string, v *int) (int, error) {
	if v == nil {
		return defaultToolPatchBytes, nil
	}
	if *v < 0 || *v > maxToolPatchBytes {
		return 0, fmt.Errorf("%s: %s must be between 0 and %d", tool, field, maxToolPatchBytes)
	}
	if *v == 0 {
		return -1, nil
	}
	return *v, nil
}

// ── git_branch_summary ───────────────────────────────────────────────

// GitBranchSummaryTool summarises the current branch against its base.
type GitBranchSummaryTool struct {
	gitInsightReadOnly
	repo string
}

func NewGitBranchSummaryTool(repo string) *GitBranchSummaryTool {
	return &GitBranchSummaryTool{repo: repo}
}
func (t *GitBranchSummaryTool) Name() string { return "git_branch_summary" }

func (t *GitBranchSummaryTool) Description() string {
	return "Read-only summary of the current branch against its base branch: branch name, upstream, merge base, commits ahead/behind, the commits ahead, changed files with line counts, the combined diff (capped at max_diff_bytes) and any uncommitted files. " +
		"Use it to explain what a branch does, to review your own work before finishing, or to draft a PR title and description. " +
		"The base defaults to origin's default branch, then main or master."
}

var gitBranchSummarySchema = json.RawMessage(`{"type":"object","properties":{` +
	`"base":{"type":"string","maxLength":256,"description":"Branch to compare with, e.g. main or origin/main. Default: origin/HEAD, then main, then master."},` +
	`"max_diff_bytes":{"type":"integer","minimum":0,"maximum":200000,"description":"Cap on the diff text. 0 omits the diff. Default 20000."},` +
	`"max_commits":{"type":"integer","minimum":1,"maximum":500,"description":"Cap on the commits listed. Default 100."}` +
	`},"additionalProperties":false}`)

func (t *GitBranchSummaryTool) Schema() json.RawMessage { return gitBranchSummarySchema }

type gitBranchSummaryInput struct {
	Base         string `json:"base"`
	MaxDiffBytes *int   `json:"max_diff_bytes"`
	MaxCommits   int    `json:"max_commits"`
}

func (t *GitBranchSummaryTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in gitBranchSummaryInput
	if err := decodeGitInsightInput(t.Name(), input, &in); err != nil {
		return nil, err
	}
	if err := requireGitInsightRepo(t.Name(), t.repo); err != nil {
		return nil, err
	}
	limit, err := gitInsightByteCap("git_branch_summary", "max_diff_bytes", in.MaxDiffBytes)
	if err != nil {
		return nil, err
	}
	if in.MaxCommits < 0 || in.MaxCommits > gitinsight.MaxLogLimit {
		return nil, fmt.Errorf("git_branch_summary: max_commits must be between 1 and %d", gitinsight.MaxLogLimit)
	}
	r, err := gitinsight.BranchSummaryWith(ctx, t.repo, gitinsight.BranchOptions{Base: in.Base, MaxDiffBytes: limit, MaxCommits: in.MaxCommits})
	if err != nil {
		return nil, fmt.Errorf("git_branch_summary: %w", err)
	}
	trimCommitBodies(r.Commits)
	return json.Marshal(r)
}

// ── pr_inbox ─────────────────────────────────────────────────────────

// PRInboxTool lists the signed-in GitHub user's open pull requests, grouped
// by what needs doing. runGH is swappable for tests.
type PRInboxTool struct {
	gitInsightReadOnly
	runGH gitinsight.GHRunner
}

func NewPRInboxTool() *PRInboxTool  { return &PRInboxTool{runGH: gitinsight.DefaultGH} }
func (t *PRInboxTool) Name() string { return "pr_inbox" }

func (t *PRInboxTool) Description() string {
	return "Read-only inbox of the signed-in GitHub user's open pull requests across all repositories, via the gh CLI, grouped in priority order: " +
		"needs_review (your review is requested), ci_failing, changes_requested, ready_to_merge, conflicts, waiting, drafts (your PRs), and assigned. " +
		"Each PR has repo, number, title, url, author, draft, review decision, mergeable state and CI rollup. " +
		"Use it to decide what to work on next or when asked what PRs need attention. Requires gh to be installed and signed in; it never changes anything on GitHub."
}

var prInboxSchema = json.RawMessage(`{"type":"object","properties":{` +
	`"include_empty":{"type":"boolean","description":"Also list groups with no PRs. Default false."}` +
	`},"additionalProperties":false}`)

func (t *PRInboxTool) Schema() json.RawMessage { return prInboxSchema }

type prInboxInput struct {
	IncludeEmpty bool `json:"include_empty"`
}

func (t *PRInboxTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in prInboxInput
	if err := decodeGitInsightInput(t.Name(), input, &in); err != nil {
		return nil, err
	}
	run := t.runGH
	if run == nil {
		run = gitinsight.DefaultGH
	}
	inbox, err := gitinsight.PRInbox(ctx, run)
	if err != nil {
		return nil, fmt.Errorf("pr_inbox: %w", err)
	}
	if !in.IncludeEmpty {
		kept := inbox.Groups[:0]
		for _, g := range inbox.Groups {
			if len(g.Items) > 0 {
				kept = append(kept, g)
			}
		}
		inbox.Groups = kept
	}
	return json.Marshal(inbox)
}

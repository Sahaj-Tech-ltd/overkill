package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gitinsight"
)

// gitxRunGH is the gh runner `overkill gitx inbox` uses; tests replace it.
var gitxRunGH gitinsight.GHRunner = gitinsight.DefaultGH

func init() { rootCmd.AddCommand(newGitxCommand()) }

// newGitxCommand builds `overkill gitx`: read-only git history, blame,
// commit, branch and PR-inbox views. It needs no Overkill config.
func newGitxCommand() *cobra.Command {
	var repo string
	var asJSON bool
	root := &cobra.Command{
		Use:   "gitx",
		Short: "Read-only git insight: history, blame, commit details, branch summary, PR inbox",
		Long: `Read-only views of a git repository and your GitHub pull requests.

  overkill gitx history [path] [--line 10,20] [--limit 30] [--author name]
  overkill gitx blame <path> [--line 10,20]
  overkill gitx show <rev>
  overkill gitx branch [--base main]
  overkill gitx inbox            (needs gh, signed in)

Add --json to any of them for machine-readable output. Nothing here changes
the repository or anything on GitHub.`,
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	}
	root.PersistentFlags().StringVarP(&repo, "repo", "C", "", "repository directory (default: current directory)")
	root.PersistentFlags().BoolVar(&asJSON, "json", false, "print JSON")

	repoDir := func() (string, error) {
		if repo != "" {
			return repo, nil
		}
		return os.Getwd()
	}
	emit := func(cmd *cobra.Command, v any, human func(io.Writer)) error {
		out := cmd.OutOrStdout()
		if asJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(v)
		}
		human(out)
		return nil
	}

	var histLine, histAuthor, histRef, histGrep, histSince string
	var histLimit int
	var histFollow bool
	history := &cobra.Command{
		Use:   "history [path]",
		Short: "Commit history for the repository, a path, or a line range",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := repoDir()
			if err != nil {
				return err
			}
			opts := gitinsight.LogOptions{Ref: histRef, Limit: histLimit, Author: histAuthor, Grep: histGrep, Since: histSince, Follow: histFollow}
			if len(args) == 1 {
				opts.Path = args[0]
			}
			if histLine != "" {
				if opts.StartLine, opts.EndLine, err = gitxParseLineRange(histLine); err != nil {
					return err
				}
			}
			commits, err := gitinsight.Log(cmd.Context(), dir, opts)
			if err != nil {
				return err
			}
			return emit(cmd, commits, func(w io.Writer) { gitxPrintCommits(w, commits) })
		},
	}
	history.Flags().StringVar(&histLine, "line", "", "line range a,b (or a single line) of the path")
	history.Flags().IntVarP(&histLimit, "limit", "n", 0, "maximum commits (default 30, max 500)")
	history.Flags().StringVar(&histAuthor, "author", "", "only commits by this author (case-insensitive)")
	history.Flags().StringVar(&histGrep, "grep", "", "only commits whose message matches (case-insensitive)")
	history.Flags().StringVar(&histSince, "since", "", "only commits after this date")
	history.Flags().StringVar(&histRef, "ref", "", "start from this branch, tag, commit or range")
	history.Flags().BoolVar(&histFollow, "follow", false, "follow a file across renames")

	var blameLine, blameRev string
	blame := &cobra.Command{
		Use:   "blame <path>",
		Short: "Who last changed each line of a file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := repoDir()
			if err != nil {
				return err
			}
			var start, end int
			if blameLine != "" {
				if start, end, err = gitxParseLineRange(blameLine); err != nil {
					return err
				}
			}
			lines, err := gitinsight.Blame(cmd.Context(), dir, args[0], start, end, blameRev)
			if err != nil {
				return err
			}
			return emit(cmd, lines, func(w io.Writer) { gitxPrintBlame(w, lines) })
		},
	}
	blame.Flags().StringVar(&blameLine, "line", "", "line range a,b (or a single line)")
	blame.Flags().StringVar(&blameRev, "rev", "", "blame as of this revision (default: working tree)")

	var showPatch int
	show := &cobra.Command{
		Use:   "show [rev]",
		Short: "One commit with its changed files and patch",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := repoDir()
			if err != nil {
				return err
			}
			rev := "HEAD"
			if len(args) == 1 {
				rev = args[0]
			}
			d, err := gitinsight.Show(cmd.Context(), dir, rev, showPatch)
			if err != nil {
				return err
			}
			return emit(cmd, d, func(w io.Writer) { gitxPrintCommit(w, d) })
		},
	}
	show.Flags().IntVar(&showPatch, "max-patch", 0, "patch size cap in bytes (0: 64 KiB, negative: no patch)")

	var branchBase string
	var branchDiff int
	branch := &cobra.Command{
		Use:   "branch",
		Short: "The current branch against its base: commits, files and diff",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := repoDir()
			if err != nil {
				return err
			}
			r, err := gitinsight.BranchSummaryWith(cmd.Context(), dir, gitinsight.BranchOptions{Base: branchBase, MaxDiffBytes: branchDiff})
			if err != nil {
				return err
			}
			return emit(cmd, r, func(w io.Writer) { gitxPrintBranch(w, r) })
		},
	}
	branch.Flags().StringVar(&branchBase, "base", "", "base branch (default: origin/HEAD, then main, then master)")
	branch.Flags().IntVar(&branchDiff, "max-diff", -1, "include the diff, capped at this many bytes (0: 64 KiB; default: no diff in text output)")

	inbox := &cobra.Command{
		Use:   "inbox",
		Short: "Your open GitHub pull requests, grouped by what needs doing (uses gh)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			in, err := gitinsight.PRInbox(cmd.Context(), gitxRunGH)
			if err != nil {
				return err
			}
			return emit(cmd, in, func(w io.Writer) { gitxPrintInbox(w, in) })
		},
	}

	root.AddCommand(history, blame, show, branch, inbox)
	return root
}

// parseLineRange reads "a,b", "a-b", "a:b" or "a" into a 1-based inclusive range.
func gitxParseLineRange(s string) (int, int, error) {
	s = strings.TrimSpace(s)
	sep := strings.IndexAny(s, ",-:")
	startText, endText := s, ""
	if sep >= 0 {
		startText, endText = strings.TrimSpace(s[:sep]), strings.TrimSpace(s[sep+1:])
	}
	start, err := strconv.Atoi(startText)
	if err != nil || start < 1 {
		return 0, 0, fmt.Errorf("--line: want a,b with 1 <= a <= b, got %q", s)
	}
	end := start
	if sep >= 0 {
		if end, err = strconv.Atoi(endText); err != nil || end < start {
			return 0, 0, fmt.Errorf("--line: want a,b with 1 <= a <= b, got %q", s)
		}
	}
	return start, end, nil
}

func gitxDate(unix int64) string {
	if unix == 0 {
		return "          "
	}
	return time.Unix(unix, 0).Local().Format("2006-01-02")
}

func gitxPRSuffix(pr int) string {
	if pr == 0 {
		return ""
	}
	return fmt.Sprintf("  (PR #%d)", pr)
}

func gitxPrintCommits(w io.Writer, commits []gitinsight.Commit) {
	if len(commits) == 0 {
		fmt.Fprintln(w, "no commits")
		return
	}
	for _, c := range commits {
		refs := ""
		if len(c.Refs) > 0 {
			refs = " [" + strings.Join(c.Refs, ", ") + "]"
		}
		subject := c.Subject
		if c.PR != 0 && !strings.Contains(subject, "#"+strconv.Itoa(c.PR)) {
			subject += gitxPRSuffix(c.PR)
		}
		fmt.Fprintf(w, "%s %s %-18s %s%s\n", c.Short, gitxDate(c.Time), gitxClip(c.Author, 18), subject, refs)
	}
}

func gitxPrintBlame(w io.Writer, lines []gitinsight.BlameLine) {
	width := len(strconv.Itoa(len(lines)))
	if n := len(lines); n > 0 {
		width = len(strconv.Itoa(lines[n-1].Line))
	}
	for _, l := range lines {
		who, short := gitxClip(l.Author, 14), l.Short
		if l.Uncommitted {
			who, short = "(uncommitted)", "0000000"
		}
		fmt.Fprintf(w, "%s %s %-14s %*d| %s\n", short, gitxDate(l.Time), who, width, l.Line, l.Content)
	}
}

func gitxPrintCommit(w io.Writer, d *gitinsight.CommitDetail) {
	fmt.Fprintf(w, "commit %s%s\n", d.Hash, gitxPRSuffix(d.PR))
	if len(d.Parents) > 1 {
		fmt.Fprintf(w, "merge  %s\n", strings.Join(d.Parents, " "))
	}
	fmt.Fprintf(w, "author %s <%s>  %s\n\n    %s\n", d.Author, d.Email, d.Date, d.Subject)
	if d.Body != "" {
		fmt.Fprintln(w)
		for _, line := range strings.Split(d.Body, "\n") {
			fmt.Fprintf(w, "    %s\n", line)
		}
	}
	fmt.Fprintln(w)
	gitxPrintFiles(w, d.Files)
	if d.Patch != "" {
		fmt.Fprintf(w, "\n%s", d.Patch)
		if !strings.HasSuffix(d.Patch, "\n") {
			fmt.Fprintln(w)
		}
		if d.PatchTruncated {
			fmt.Fprintln(w, "[patch truncated; raise --max-patch]")
		}
	}
}

func gitxPrintFiles(w io.Writer, files []gitinsight.FileChange) {
	for _, f := range files {
		name := f.Path
		if f.OldPath != "" {
			name = f.OldPath + " -> " + f.Path
		}
		counts := fmt.Sprintf("+%d -%d", f.Additions, f.Deletions)
		if f.Binary {
			counts = "binary"
		}
		fmt.Fprintf(w, "  %s %-12s %s\n", f.Status, counts, name)
	}
}

func gitxPrintBranch(w io.Writer, r *gitinsight.BranchReport) {
	name := r.Branch
	if r.Detached {
		name = "(detached at " + gitxShort(r.Head) + ")"
	}
	fmt.Fprintf(w, "branch %s vs %s: %d ahead, %d behind (merge base %s)\n", name, r.Base, r.Ahead, r.Behind, gitxShort(r.MergeBase))
	if r.Upstream != "" {
		fmt.Fprintf(w, "upstream %s\n", r.Upstream)
	}
	if len(r.Commits) > 0 {
		fmt.Fprintln(w, "\ncommits:")
		gitxPrintCommits(w, r.Commits)
		if r.CommitsTruncated {
			fmt.Fprintf(w, "... and %d more\n", r.Ahead-len(r.Commits))
		}
	}
	if len(r.Files) > 0 {
		fmt.Fprintf(w, "\nfiles (+%d -%d):\n", r.Additions, r.Deletions)
		gitxPrintFiles(w, r.Files)
	}
	if r.Dirty {
		fmt.Fprintf(w, "\nuncommitted: %s\n", strings.Join(r.UncommittedFiles, ", "))
	}
	if r.Diff != "" {
		fmt.Fprintf(w, "\n%s", r.Diff)
		if r.DiffTruncated {
			fmt.Fprintln(w, "\n[diff truncated; raise --max-diff]")
		}
	}
}

func gitxPrintInbox(w io.Writer, in *gitinsight.Inbox) {
	if in.Total == 0 {
		fmt.Fprintln(w, "no open pull requests need you")
	}
	for _, g := range in.Groups {
		if len(g.Items) == 0 {
			continue
		}
		fmt.Fprintf(w, "%s (%d)\n", g.Title, len(g.Items))
		for _, pr := range g.Items {
			var tags []string
			if pr.Draft {
				tags = append(tags, "draft")
			}
			if pr.Checks != "" {
				tags = append(tags, "ci:"+strings.ToLower(pr.Checks))
			}
			if pr.ReviewDecision != "" {
				tags = append(tags, strings.ToLower(strings.ReplaceAll(pr.ReviewDecision, "_", " ")))
			}
			if pr.Mergeable == "CONFLICTING" {
				tags = append(tags, "conflicts")
			}
			extra := ""
			if len(tags) > 0 {
				extra = "  [" + strings.Join(tags, ", ") + "]"
			}
			fmt.Fprintf(w, "  %s#%d %s (@%s)%s\n    %s\n", pr.Repo, pr.Number, pr.Title, pr.Author, extra, pr.URL)
		}
	}
	for _, warn := range in.Warnings {
		fmt.Fprintf(w, "warning: %s\n", warn)
	}
}

func gitxShort(h string) string {
	if len(h) > 7 {
		return h[:7]
	}
	return h
}

func gitxClip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

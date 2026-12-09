package gitinsight

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Commit is one commit as Log, Show and BranchSummary report it.
type Commit struct {
	Hash    string   `json:"hash"`
	Short   string   `json:"short"`
	Parents []string `json:"parents"`
	Author  string   `json:"author"`
	Email   string   `json:"email"`
	// Time is the author time in Unix seconds; Date is the same instant in
	// RFC 3339 with the author's time zone.
	Time    int64    `json:"time"`
	Date    string   `json:"date"`
	Subject string   `json:"subject"`
	Body    string   `json:"body,omitempty"`
	Refs    []string `json:"refs,omitempty"`
	// PR is the pull request number parsed from the subject, or 0.
	PR int `json:"pr,omitempty"`
}

// LogOptions selects commits for Log.
type LogOptions struct {
	// Path limits history to one file or directory (repository-relative).
	Path string
	// Ref is where to start (a branch, tag, hash or "a..b" range). Default HEAD.
	Ref string
	// Limit is the maximum number of commits (default 30, max 500).
	Limit int
	// Author, Grep and Since are passed to git log's --author, --grep and
	// --since. Author and Grep match case-insensitively.
	Author string
	Grep   string
	Since  string
	// StartLine and EndLine (1-based, inclusive) with Path give the history
	// of that line range (git log -L). EndLine 0 means StartLine only.
	StartLine int
	EndLine   int
	// Follow continues a single file's history across renames. Ignored with
	// a line range, which already tracks the lines.
	Follow bool
}

// logFormat starts every record with RS and ends every field, including the
// last, with US. Anything after the last US (the patch git log -L prints) is
// discarded.
const logFormat = "--format=%x1e%H%x1f%h%x1f%P%x1f%an%x1f%ae%x1f%at%x1f%aI%x1f%D%x1f%s%x1f%b%x1f"

const logFields = 10

// Log returns commits newest first.
func Log(ctx context.Context, repo string, opts LogOptions) ([]Commit, error) {
	limit := opts.Limit
	if limit < 0 {
		return nil, fmt.Errorf("%w: limit must not be negative", ErrInvalidArgument)
	}
	if limit == 0 {
		limit = DefaultLogLimit
	}
	if limit > MaxLogLimit {
		limit = MaxLogLimit
	}
	if err := ValidateRef(opts.Ref); err != nil {
		return nil, err
	}
	for _, f := range []struct{ name, v string }{{"author", opts.Author}, {"grep", opts.Grep}, {"since", opts.Since}} {
		if err := validateFilter(f.name, f.v); err != nil {
			return nil, err
		}
	}
	var p string
	if opts.Path != "" {
		var err error
		if p, err = CleanPath(opts.Path); err != nil {
			return nil, err
		}
	}
	hasRange := opts.StartLine != 0 || opts.EndLine != 0
	if hasRange {
		if p == "" {
			return nil, fmt.Errorf("%w: a line range needs a path", ErrInvalidArgument)
		}
		if _, _, err := lineRange(opts.StartLine, opts.EndLine); err != nil {
			return nil, err
		}
	}

	args := []string{"log", "--no-color", "--no-ext-diff", "--no-textconv", logFormat, "--max-count=" + strconv.Itoa(limit)}
	if opts.Author != "" || opts.Grep != "" {
		args = append(args, "--regexp-ignore-case")
	}
	if opts.Author != "" {
		args = append(args, "--author="+opts.Author)
	}
	if opts.Grep != "" {
		args = append(args, "--grep="+opts.Grep)
	}
	if opts.Since != "" {
		args = append(args, "--since="+opts.Since)
	}
	if hasRange {
		start, end, _ := lineRange(opts.StartLine, opts.EndLine)
		args = append(args, fmt.Sprintf("-L%d,%d:%s", start, end, p))
	} else if opts.Follow && p != "" {
		args = append(args, "--follow")
	}
	if opts.Ref != "" {
		args = append(args, opts.Ref)
	}
	args = append(args, "--")
	if p != "" && !hasRange {
		args = append(args, p)
	}
	out, truncated, err := runGit(ctx, repo, 0, args...)
	if err != nil {
		return nil, err
	}
	commits := parseLog(string(out), truncated)
	if len(commits) > limit {
		commits = commits[:limit]
	}
	return commits, nil
}

// lineRange normalises a 1-based inclusive range.
func lineRange(start, end int) (int, int, error) {
	if start == 0 && end > 0 {
		start = 1
	}
	if end == 0 {
		end = start
	}
	if start < 1 || end < start {
		return 0, 0, fmt.Errorf("%w: bad line range %d,%d", ErrInvalidArgument, start, end)
	}
	return start, end, nil
}

func parseLog(out string, truncated bool) []Commit {
	records := strings.Split(out, "\x1e")
	if truncated && len(records) > 0 {
		records = records[:len(records)-1] // the last record may be cut short
	}
	commits := make([]Commit, 0, len(records))
	for _, rec := range records {
		f := strings.Split(rec, "\x1f")
		if len(f) < logFields {
			continue
		}
		hash := strings.TrimSpace(f[0])
		if hash == "" {
			continue
		}
		c := Commit{
			Hash:    hash,
			Short:   strings.TrimSpace(f[1]),
			Parents: strings.Fields(f[2]),
			Author:  f[3],
			Email:   f[4],
			Date:    strings.TrimSpace(f[6]),
			Subject: f[8],
			Body:    strings.TrimSpace(f[9]),
		}
		if c.Parents == nil {
			c.Parents = []string{}
		}
		c.Time, _ = strconv.ParseInt(strings.TrimSpace(f[5]), 10, 64)
		if c.Date == "" && c.Time != 0 {
			c.Date = time.Unix(c.Time, 0).UTC().Format(time.RFC3339)
		}
		if refs := strings.TrimSpace(f[7]); refs != "" {
			for _, r := range strings.Split(refs, ", ") {
				if r = strings.TrimSpace(r); r != "" {
					c.Refs = append(c.Refs, r)
				}
			}
		}
		c.PR = PRFromSubject(c.Subject)
		commits = append(commits, c)
	}
	return commits
}

var (
	prSuffixRE = regexp.MustCompile(`\(#(\d+)\)\s*$`)
	prMergeRE  = regexp.MustCompile(`^Merge pull request #(\d+) from `)
)

// PRFromSubject returns the pull request number in a commit subject: a
// squash-merge suffix "(#123)" or a merge commit "Merge pull request #123
// from ...". It returns 0 when there is none.
func PRFromSubject(subject string) int {
	subject = strings.TrimSpace(subject)
	if m := prMergeRE.FindStringSubmatch(subject); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	if m := prSuffixRE.FindStringSubmatch(subject); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

package gitinsight

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// BlameLine is one line of a file with the commit that last changed it.
type BlameLine struct {
	Line    int    `json:"line"`
	Hash    string `json:"hash"`
	Short   string `json:"short"`
	Author  string `json:"author"`
	Email   string `json:"email"`
	Time    int64  `json:"time"`
	Date    string `json:"date"`
	Summary string `json:"summary"`
	PR      int    `json:"pr,omitempty"`
	// Uncommitted marks lines changed in the working tree and not committed.
	Uncommitted bool `json:"uncommitted,omitempty"`
	// Path is the file's name in that commit when it differs (renames).
	Path    string `json:"path,omitempty"`
	Content string `json:"content"`
}

// BlameHunk is a run of consecutive lines last changed by the same commit.
type BlameHunk struct {
	StartLine   int      `json:"start_line"`
	EndLine     int      `json:"end_line"`
	Hash        string   `json:"hash"`
	Short       string   `json:"short"`
	Author      string   `json:"author"`
	Email       string   `json:"email"`
	Time        int64    `json:"time"`
	Date        string   `json:"date"`
	Summary     string   `json:"summary"`
	PR          int      `json:"pr,omitempty"`
	Uncommitted bool     `json:"uncommitted,omitempty"`
	Path        string   `json:"path,omitempty"`
	Lines       []string `json:"lines"`
}

// Blame reports who last changed each line of path. start and end are
// 1-based and inclusive; 0,0 means the whole file and end 0 means to the end
// of the file. rev blames the file as of that revision; empty means the
// working tree, where uncommitted lines are flagged.
func Blame(ctx context.Context, repo, path string, start, end int, rev string) ([]BlameLine, error) {
	p, err := CleanPath(path)
	if err != nil {
		return nil, err
	}
	if err := ValidateRef(rev); err != nil {
		return nil, err
	}
	if start < 0 || end < 0 || (end > 0 && start > end) {
		return nil, fmt.Errorf("%w: bad line range %d,%d", ErrInvalidArgument, start, end)
	}
	args := []string{"blame", "--porcelain"}
	switch {
	case start > 0 && end > 0:
		args = append(args, fmt.Sprintf("-L%d,%d", start, end))
	case start > 0:
		args = append(args, fmt.Sprintf("-L%d,", start))
	case end > 0:
		args = append(args, fmt.Sprintf("-L1,%d", end))
	}
	if rev != "" {
		args = append(args, rev)
	}
	args = append(args, "--", p)
	out, truncated, err := runGit(ctx, repo, 0, args...)
	if err != nil {
		return nil, err
	}
	return parseBlame(string(out), p, truncated), nil
}

type blameCommit struct {
	author, email, summary, tz, filename string
	time                                 int64
}

func isHexHash(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func isZeroHash(s string) bool { return strings.Trim(s, "0") == "" }

func parseBlame(out, path string, truncated bool) []BlameLine {
	commits := map[string]*blameCommit{}
	var lines []BlameLine
	var curHash, curFile string
	var curLine int
	var cur *blameCommit
	rows := strings.Split(out, "\n")
	if truncated && len(rows) > 0 {
		rows = rows[:len(rows)-1]
	}
	for _, row := range rows {
		if strings.HasPrefix(row, "\t") {
			if cur == nil {
				continue
			}
			bl := BlameLine{
				Line:        curLine,
				Hash:        curHash,
				Short:       shortHash(curHash),
				Author:      cur.author,
				Email:       cur.email,
				Time:        cur.time,
				Date:        formatTime(cur.time, cur.tz),
				Summary:     cur.summary,
				Uncommitted: isZeroHash(curHash),
				Content:     strings.TrimSuffix(row[1:], "\r"),
			}
			if !bl.Uncommitted {
				bl.PR = PRFromSubject(bl.Summary)
			}
			if curFile != "" && curFile != path {
				bl.Path = curFile
			}
			lines = append(lines, bl)
			continue
		}
		fields := strings.Fields(row)
		if len(fields) >= 3 && isHexHash(fields[0]) {
			curHash = fields[0]
			curLine, _ = strconv.Atoi(fields[2])
			cur = commits[curHash]
			if cur == nil {
				cur = &blameCommit{}
				commits[curHash] = cur
			}
			curFile = cur.filename
			continue
		}
		if cur == nil {
			continue
		}
		key, val, _ := strings.Cut(row, " ")
		switch key {
		case "author":
			cur.author = val
		case "author-mail":
			cur.email = strings.TrimSuffix(strings.TrimPrefix(val, "<"), ">")
		case "author-time":
			cur.time, _ = strconv.ParseInt(val, 10, 64)
		case "author-tz":
			cur.tz = val
		case "summary":
			cur.summary = val
		case "filename":
			cur.filename = val
			curFile = val
		}
	}
	if lines == nil {
		lines = []BlameLine{}
	}
	return lines
}

func shortHash(h string) string {
	if len(h) > 7 {
		return h[:7]
	}
	return h
}

// formatTime renders Unix seconds in the "+hhmm" zone git reports.
func formatTime(unix int64, tz string) string {
	if unix == 0 {
		return ""
	}
	loc := time.UTC
	if len(tz) == 5 && (tz[0] == '+' || tz[0] == '-') {
		h, err1 := strconv.Atoi(tz[1:3])
		m, err2 := strconv.Atoi(tz[3:5])
		if err1 == nil && err2 == nil {
			off := h*3600 + m*60
			if tz[0] == '-' {
				off = -off
			}
			loc = time.FixedZone(tz, off)
		}
	}
	return time.Unix(unix, 0).In(loc).Format(time.RFC3339)
}

// GroupBlame merges consecutive lines from the same commit into hunks.
func GroupBlame(lines []BlameLine) []BlameHunk {
	hunks := []BlameHunk{}
	for _, l := range lines {
		if n := len(hunks); n > 0 {
			h := &hunks[n-1]
			if h.Hash == l.Hash && h.EndLine+1 == l.Line && h.Path == l.Path {
				h.EndLine = l.Line
				h.Lines = append(h.Lines, l.Content)
				continue
			}
		}
		hunks = append(hunks, BlameHunk{
			StartLine: l.Line, EndLine: l.Line, Hash: l.Hash, Short: l.Short,
			Author: l.Author, Email: l.Email, Time: l.Time, Date: l.Date,
			Summary: l.Summary, PR: l.PR, Uncommitted: l.Uncommitted, Path: l.Path,
			Lines: []string{l.Content},
		})
	}
	return hunks
}

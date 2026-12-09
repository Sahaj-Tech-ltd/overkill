package gitinsight

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// FileChange is one file touched by a commit or a branch.
type FileChange struct {
	Path string `json:"path"`
	// OldPath is the previous name for renames and copies.
	OldPath string `json:"old_path,omitempty"`
	// Status is git's one-letter status: A, M, D, R, C or T.
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Binary    bool   `json:"binary,omitempty"`
}

// CommitDetail is a commit with its changed files and a size-capped patch.
// Merge commits are diffed against their first parent.
type CommitDetail struct {
	Commit
	Files          []FileChange `json:"files"`
	Patch          string       `json:"patch,omitempty"`
	PatchTruncated bool         `json:"patch_truncated,omitempty"`
}

// Show returns one commit with its files and patch. maxPatchBytes caps the
// patch: 0 means DefaultPatchBytes, a negative value omits the patch.
func Show(ctx context.Context, repo, rev string, maxPatchBytes int) (*CommitDetail, error) {
	if rev == "" {
		rev = "HEAD"
	}
	if err := ValidateRef(rev); err != nil {
		return nil, err
	}
	hash, err := resolveCommit(ctx, repo, rev)
	if err != nil {
		return nil, err
	}
	commits, err := Log(ctx, repo, LogOptions{Ref: hash, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(commits) == 0 {
		return nil, fmt.Errorf("gitinsight: commit %s not found", rev)
	}
	d := &CommitDetail{Commit: commits[0]}
	diffArgs := []string{"show", "--format=", "-M", "-m", "--first-parent", "--no-color", "--no-ext-diff", "--no-textconv"}
	d.Files, err = changedFiles(ctx, repo, diffArgs, []string{hash, "--"})
	if err != nil {
		return nil, err
	}
	if limit, none := patchLimit(maxPatchBytes); !none {
		args := append(append([]string{}, diffArgs...), "--patch", hash, "--")
		d.Patch, d.PatchTruncated, err = cappedText(ctx, repo, limit, args...)
		if err != nil {
			return nil, err
		}
	}
	return d, nil
}

// resolveCommit turns rev into a full commit hash, peeling tags.
func resolveCommit(ctx context.Context, repo, rev string) (string, error) {
	out, err := gitText(ctx, repo, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil || out == "" {
		return "", fmt.Errorf("gitinsight: %q is not a commit in this repository", rev)
	}
	return out, nil
}

// cappedText runs git and returns at most limit bytes of output.
func cappedText(ctx context.Context, repo string, limit int, args ...string) (string, bool, error) {
	out, truncated, err := runGit(ctx, repo, limit+1, args...)
	if err != nil {
		return "", false, err
	}
	s := string(out)
	cut, over := truncateText(s, limit)
	return cut, truncated || over, nil
}

// changedFiles merges --numstat (line counts) with --name-status (status
// letters) for the same diff. base is the diff command and its options; tail
// is the revisions and "--".
func changedFiles(ctx context.Context, repo string, base, tail []string) ([]FileChange, error) {
	numArgs := append(append(append([]string{}, base...), "--numstat", "-z"), tail...)
	numOut, _, err := runGit(ctx, repo, 0, numArgs...)
	if err != nil {
		return nil, err
	}
	stArgs := append(append(append([]string{}, base...), "--name-status", "-z"), tail...)
	stOut, _, err := runGit(ctx, repo, 0, stArgs...)
	if err != nil {
		return nil, err
	}
	statuses := parseNameStatusZ(string(stOut))
	files := parseNumstatZ(string(numOut))
	for i := range files {
		if st, ok := statuses[files[i].Path]; ok {
			files[i].Status = st.status
			if files[i].OldPath == "" {
				files[i].OldPath = st.old
			}
		} else if files[i].OldPath != "" {
			files[i].Status = "R"
		} else {
			files[i].Status = "M"
		}
	}
	return files, nil
}

func parseNumstatZ(out string) []FileChange {
	files := []FileChange{}
	toks := strings.Split(out, "\x00")
	for i := 0; i < len(toks); i++ {
		t := strings.TrimLeft(toks[i], "\r\n")
		if t == "" {
			continue
		}
		parts := strings.SplitN(t, "\t", 3)
		if len(parts) < 3 {
			continue
		}
		fc := FileChange{Path: parts[2]}
		if parts[0] == "-" && parts[1] == "-" {
			fc.Binary = true
		} else {
			fc.Additions, _ = strconv.Atoi(parts[0])
			fc.Deletions, _ = strconv.Atoi(parts[1])
		}
		if fc.Path == "" { // rename or copy: old and new names follow
			if i+2 >= len(toks) {
				break
			}
			fc.OldPath, fc.Path = toks[i+1], toks[i+2]
			i += 2
		}
		files = append(files, fc)
	}
	return files
}

type nameStatus struct{ status, old string }

func parseNameStatusZ(out string) map[string]nameStatus {
	m := map[string]nameStatus{}
	toks := strings.Split(out, "\x00")
	for i := 0; i < len(toks); {
		st := strings.TrimLeft(toks[i], "\r\n")
		if st == "" {
			i++
			continue
		}
		code := st[:1]
		if code == "R" || code == "C" {
			if i+2 >= len(toks) {
				break
			}
			m[toks[i+2]] = nameStatus{status: code, old: toks[i+1]}
			i += 3
			continue
		}
		if i+1 >= len(toks) {
			break
		}
		m[toks[i+1]] = nameStatus{status: code}
		i += 2
	}
	return m
}

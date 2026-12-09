package codeintel

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MaxSliceLines bounds one read_file_slice call.
const MaxSliceLines = 600

// SliceOptions selects lines of one file.
type SliceOptions struct {
	Workspace string
	Repo      string // registered repository name; "" = the workspace
	Path      string // repository-relative (or absolute inside it)
	Start     int    // 1-based, default 1
	End       int    // inclusive, default Start+149
	Rev       string // read the file at a git revision instead of disk
	// Symbol, when Path is empty, reads the body of that symbol's first
	// definition (see Definitions).
	Symbol string
}

// Slice is a numbered excerpt of a file.
type Slice struct {
	Repo    string   `json:"repo"`
	Path    string   `json:"path"`
	Rev     string   `json:"rev,omitempty"`
	Start   int      `json:"start"`
	End     int      `json:"end"`
	Total   int      `json:"total_lines"`
	Text    string   `json:"text"` // "  12| line" per line
	Symbols []Symbol `json:"symbols,omitempty"`
}

// ReadSlice returns lines Start..End of a file in the workspace or a
// registered repository, refusing paths that leave the repository.
func (e *Engine) ReadSlice(ctx context.Context, opts SliceOptions) (*Slice, error) {
	root, repoName, err := e.repoRoot(ctx, opts.Workspace, opts.Repo)
	if err != nil {
		return nil, err
	}
	if opts.Path == "" && opts.Symbol != "" {
		defs, err := e.Definitions(ctx, NavOptions{Workspace: root, Symbol: opts.Symbol, Max: 1})
		if err != nil {
			return nil, err
		}
		if len(defs.Locations) == 0 {
			return nil, fmt.Errorf("no definition of %q", opts.Symbol)
		}
		d := defs.Locations[0]
		opts.Path, opts.Start, opts.End = d.Path, d.Line, 0
		if s, err := e.Shard(ctx, root, false); err == nil {
			for _, f := range s.Files {
				if f.Path == d.Path && f.Branches&1 != 0 {
					for _, sym := range f.Symbols {
						if sym.Line == d.Line && sym.EndLine >= sym.Line {
							opts.End = sym.EndLine
						}
					}
				}
			}
		}
		// Include the doc comment above the definition.
		opts.Start = max(1, opts.Start-6)
	}
	rel, err := safeRel(root, opts.Path)
	if err != nil {
		return nil, err
	}
	var content []byte
	if opts.Rev != "" {
		out, err := gitCmd(ctx, root, "show", opts.Rev+":"+rel).Output()
		if err != nil {
			return nil, fmt.Errorf("%s at %s: not found", rel, opts.Rev)
		}
		content = out
	} else {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if real, err := filepath.EvalSymlinks(full); err == nil {
			if realRoot, err := filepath.EvalSymlinks(root); err == nil {
				if r, err := filepath.Rel(realRoot, real); err != nil || strings.HasPrefix(r, "..") {
					return nil, errors.New("path leaves the repository")
				}
			}
		}
		info, err := os.Stat(full)
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			return nil, fmt.Errorf("%s is a folder", rel)
		}
		if info.Size() > 8*MaxFileBytes {
			return nil, fmt.Errorf("%s is too large (%d bytes)", rel, info.Size())
		}
		if content, err = os.ReadFile(full); err != nil {
			return nil, err
		}
	}
	if looksBinary(content) {
		return nil, fmt.Errorf("%s is a binary file", rel)
	}
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	start := opts.Start
	if start < 1 {
		start = 1
	}
	end := opts.End
	if end <= 0 {
		end = start + 149
	}
	if end-start+1 > MaxSliceLines {
		end = start + MaxSliceLines - 1
	}
	if end > len(lines) {
		end = len(lines)
	}
	if start > len(lines) {
		return nil, fmt.Errorf("%s has %d lines", rel, len(lines))
	}
	width := len(fmt.Sprint(end))
	var b strings.Builder
	for n := start; n <= end; n++ {
		fmt.Fprintf(&b, "%*d| %s\n", width, n, strings.TrimRight(lines[n-1], "\r"))
	}
	sl := &Slice{Repo: repoName, Path: rel, Rev: opts.Rev, Start: start, End: end, Total: len(lines), Text: b.String()}
	for _, sym := range extractSymbols(rel, content) {
		if sym.Line >= start && sym.Line <= end && sym.Kind != "field" {
			sl.Symbols = append(sl.Symbols, sym)
		}
	}
	return sl, nil
}

// repoRoot resolves a repository name (or the workspace) to its root.
func (e *Engine) repoRoot(ctx context.Context, workspace, repo string) (string, string, error) {
	if repo == "" {
		root, err := NormalizeRoot(ctx, workspace)
		if err != nil {
			return "", "", err
		}
		return root, filepath.Base(root), nil
	}
	repos, err := e.Repos()
	if err != nil {
		return "", "", err
	}
	for _, r := range repos {
		if r.Name == repo {
			return r.Root, r.Name, nil
		}
	}
	return "", "", fmt.Errorf("no registered repository %q", repo)
}

// safeRel turns p into a clean slash path inside root.
func safeRel(root, p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("give a path")
	}
	if strings.ContainsRune(p, 0) {
		return "", errors.New("invalid path")
	}
	if filepath.IsAbs(p) {
		r, err := filepath.Rel(root, p)
		if err != nil {
			return "", errors.New("path is outside the repository")
		}
		p = r
	}
	p = filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))
	if p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
		return "", errors.New("path is outside the repository")
	}
	return p, nil
}

package repomap

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// maxFileBytes skips generated or vendored blobs that would dominate parse time.
const maxFileBytes = 1 << 20

// maxFiles bounds a single map build on very large monorepos.
const maxFiles = 20000

var skipDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true, "node_modules": true, "vendor": true,
	"build": true, "dist": true, "out": true, "target": true, "bin": true, "obj": true,
	".venv": true, "venv": true, "__pycache__": true, ".next": true, ".nuxt": true,
	".cache": true, ".gradle": true, ".idea": true, ".overkill-worktrees": true,
	".tox": true, ".mypy_cache": true, ".pytest_cache": true, "coverage": true,
}

// languageOf maps a file extension to the extractor that handles it.
func languageOf(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go":
		return "go"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "js"
	case ".ts", ".tsx", ".mts", ".cts":
		return "ts"
	case ".py", ".pyi":
		return "python"
	case ".rs":
		return "rust"
	case ".java":
		return "java"
	}
	return ""
}

// listFiles returns workspace-relative, slash-separated paths of source files
// the map understands. It prefers `git ls-files` so .gitignore is honoured and
// falls back to a filtered directory walk outside git repositories.
func listFiles(ctx context.Context, root string) ([]string, error) {
	if files, ok := gitFiles(ctx, root); ok {
		return files, nil
	}
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if path != root && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || languageOf(path) == "" {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		files = append(files, filepath.ToSlash(rel))
		if len(files) >= maxFiles {
			return filepath.SkipAll
		}
		return nil
	})
	return files, err
}

func gitFiles(ctx context.Context, root string) ([]string, bool) {
	cmd := exec.CommandContext(ctx, "git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	var files []string
	seen := map[string]bool{}
	for _, raw := range bytes.Split(out, []byte{0}) {
		rel := string(raw)
		if rel == "" || seen[rel] || languageOf(rel) == "" || inSkippedDir(rel) {
			continue
		}
		seen[rel] = true
		files = append(files, rel)
		if len(files) >= maxFiles {
			break
		}
	}
	return files, true
}

// Tracked files are the project's own choice; only drop third-party trees and
// Overkill's own nested worktrees.
var gitSkipDirs = map[string]bool{"vendor": true, "node_modules": true, ".overkill-worktrees": true}

func inSkippedDir(rel string) bool {
	parts := strings.Split(rel, "/")
	for _, p := range parts[:len(parts)-1] {
		if gitSkipDirs[p] {
			return true
		}
	}
	return false
}

// looksBinary reports whether data has a NUL byte in its first 8 KiB.
func looksBinary(data []byte) bool {
	if len(data) > 8192 {
		data = data[:8192]
	}
	return bytes.IndexByte(data, 0) >= 0
}

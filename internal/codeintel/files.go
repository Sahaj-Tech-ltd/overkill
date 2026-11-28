package codeintel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// MaxFileBytes skips blobs larger than this (bundles, data dumps).
	MaxFileBytes = 1 << 20
	// MaxFiles bounds one repository's index.
	MaxFiles = 50000
)

// WorktreeBranch is the branch label for the files on disk, including
// uncommitted changes.
const WorktreeBranch = "worktree"

var walkSkipDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true, "node_modules": true, "vendor": true,
	"build": true, "dist": true, "out": true, "target": true, "bin": true, "obj": true,
	".venv": true, "venv": true, "__pycache__": true, ".next": true, ".cache": true,
	".idea": true, ".overkill-worktrees": true, "coverage": true,
}

// sourceFile is one file to index before its content is read.
type sourceFile struct {
	Path    string // slash-separated, relative to the repo root
	Blob    string // git blob id when known from git ls-tree
	Size    int64
	ModTime int64
}

func gitCmd(ctx context.Context, root string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root, "-c", "core.quotepath=off"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	hideWindow(cmd)
	return cmd
}

func gitOutput(ctx context.Context, root string, args ...string) (string, error) {
	out, err := gitCmd(ctx, root, args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if ok := asExitError(err, &ee); ok && len(ee.Stderr) > 0 {
			return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(ee.Stderr)))
		}
		return "", err
	}
	return string(out), nil
}

func asExitError(err error, target **exec.ExitError) bool {
	ee, ok := err.(*exec.ExitError)
	if ok {
		*target = ee
	}
	return ok
}

// isGitRepo reports whether root is inside a git work tree.
func isGitRepo(ctx context.Context, root string) bool {
	out, err := gitOutput(ctx, root, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

// listWorktree returns the files on disk under root that should be indexed:
// tracked and untracked-but-not-ignored files in a git repository, or a
// filtered walk elsewhere.
func listWorktree(ctx context.Context, root string, ig *Ignore) ([]sourceFile, error) {
	var rels []string
	if out, err := gitCmd(ctx, root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output(); err == nil {
		seen := map[string]bool{}
		for _, raw := range bytes.Split(out, []byte{0}) {
			rel := string(raw)
			if rel == "" || seen[rel] {
				continue
			}
			seen[rel] = true
			rels = append(rels, rel)
		}
	} else {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if p == root {
					return err
				}
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() {
				if p != root && (walkSkipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if rel, err := filepath.Rel(root, p); err == nil {
				rels = append(rels, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	files := make([]sourceFile, 0, len(rels))
	for _, rel := range rels {
		if ig.Match(rel) {
			continue
		}
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || !info.Mode().IsRegular() || info.Size() > MaxFileBytes || info.Size() == 0 {
			continue
		}
		files = append(files, sourceFile{Path: rel, Size: info.Size(), ModTime: info.ModTime().UnixNano()})
		if len(files) >= MaxFiles {
			break
		}
	}
	return files, nil
}

// listRevision returns the blobs at a git revision (branch, tag or commit).
func listRevision(ctx context.Context, root, rev string, ig *Ignore) ([]sourceFile, error) {
	out, err := gitCmd(ctx, root, "ls-tree", "-r", "-z", "--long", "--full-tree", rev).Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-tree %s: %w", rev, err)
	}
	var files []sourceFile
	for _, raw := range bytes.Split(out, []byte{0}) {
		// "<mode> blob <sha> <size>\t<path>"
		line := string(raw)
		tab := strings.IndexByte(line, '\t')
		if tab < 0 {
			continue
		}
		meta := strings.Fields(line[:tab])
		rel := line[tab+1:]
		if len(meta) != 4 || meta[1] != "blob" || ig.Match(rel) {
			continue
		}
		size, _ := strconv.ParseInt(meta[3], 10, 64)
		if size <= 0 || size > MaxFileBytes {
			continue
		}
		files = append(files, sourceFile{Path: rel, Blob: meta[2], Size: size})
		if len(files) >= MaxFiles {
			break
		}
	}
	return files, nil
}

// blobReader streams blob contents through one `git cat-file --batch`.
type blobReader struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

func newBlobReader(ctx context.Context, root string) (*blobReader, error) {
	cmd := gitCmd(ctx, root, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &blobReader{cmd: cmd, in: in, out: bufio.NewReaderSize(outPipe, 1<<16)}, nil
}

// Read returns the content of an object name such as a blob id or `rev:path`.
func (b *blobReader) Read(object string) ([]byte, error) {
	if _, err := io.WriteString(b.in, object+"\n"); err != nil {
		return nil, err
	}
	header, err := b.out.ReadString('\n')
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(header)
	if len(fields) == 2 && fields[1] == "missing" {
		return nil, fmt.Errorf("%s: not found", object)
	}
	if len(fields) != 3 {
		return nil, fmt.Errorf("cat-file: unexpected header %q", header)
	}
	size, err := strconv.Atoi(fields[2])
	if err != nil {
		return nil, err
	}
	data := make([]byte, size+1) // content plus trailing newline
	if _, err := io.ReadFull(b.out, data); err != nil {
		return nil, err
	}
	return data[:size], nil
}

func (b *blobReader) Close() {
	b.in.Close()
	_ = b.cmd.Wait()
}

// blobID is the git blob id of content, so identical files on disk and in
// branches share one index entry.
func blobID(content []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(content))
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

// looksBinary reports a NUL byte in the first 8 KiB.
func looksBinary(data []byte) bool {
	if len(data) > 8192 {
		data = data[:8192]
	}
	return bytes.IndexByte(data, 0) >= 0
}

// looksGenerated spots the conventional generated-code header.
func looksGenerated(rel string, data []byte) bool {
	head := data
	if len(head) > 2048 {
		head = head[:2048]
	}
	if bytes.Contains(head, []byte("Code generated")) && bytes.Contains(head, []byte("DO NOT EDIT")) {
		return true
	}
	return bytes.Contains(head, []byte("@generated")) || strings.HasSuffix(rel, ".pb.go") || strings.HasSuffix(rel, "_pb2.py")
}

func isTestPath(rel string) bool {
	base := filepath.Base(rel)
	return strings.HasSuffix(base, "_test.go") || strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") ||
		strings.HasPrefix(base, "test_") || strings.Contains("/"+rel, "/test/") || strings.Contains("/"+rel, "/tests/") ||
		strings.Contains("/"+rel, "/testdata/") || strings.Contains("/"+rel, "/__tests__/")
}

// langOf names a file's language for `lang:` filters and display.
func langOf(rel string) string {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".go":
		return "go"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	case ".ts", ".tsx", ".mts", ".cts":
		return "typescript"
	case ".py", ".pyi":
		return "python"
	case ".rs":
		return "rust"
	case ".java":
		return "java"
	case ".kt", ".kts":
		return "kotlin"
	case ".c", ".h":
		return "c"
	case ".cc", ".cpp", ".cxx", ".hpp", ".hh":
		return "cpp"
	case ".cs":
		return "csharp"
	case ".rb":
		return "ruby"
	case ".php":
		return "php"
	case ".swift":
		return "swift"
	case ".sh", ".bash", ".zsh":
		return "shell"
	case ".ps1", ".psm1":
		return "powershell"
	case ".md", ".mdx", ".markdown":
		return "markdown"
	case ".json":
		return "json"
	case ".yaml", ".yml":
		return "yaml"
	case ".toml":
		return "toml"
	case ".html", ".htm":
		return "html"
	case ".css", ".scss":
		return "css"
	case ".sql":
		return "sql"
	case ".proto":
		return "protobuf"
	}
	return ""
}

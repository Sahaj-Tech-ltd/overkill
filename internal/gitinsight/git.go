// Package gitinsight answers read-only questions about a git repository:
// commit history (for a path or a line range), blame, commit details, a
// summary of the current branch against its base, and an inbox of the
// signed-in user's GitHub pull requests.
//
// Everything shells out to the git (and, for the inbox, gh) binaries. No
// command here writes to the repository: git runs with optional locks
// disabled, prompts disabled, literal pathspecs and no external diff or
// textconv drivers, and every user-supplied path or ref is validated so it
// can never be read as a git option.
package gitinsight

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ErrInvalidArgument wraps every input validation failure.
var ErrInvalidArgument = errors.New("gitinsight: invalid argument")

// ErrGitNotFound is returned when the git binary is not on PATH.
var ErrGitNotFound = errors.New("gitinsight: git not found on PATH")

const (
	// DefaultLogLimit is the number of commits Log returns when Limit is 0.
	DefaultLogLimit = 30
	// MaxLogLimit is the largest Limit Log accepts.
	MaxLogLimit = 500
	// DefaultPatchBytes caps a patch or diff when the caller passes 0.
	DefaultPatchBytes = 64 << 10
	// MaxPatchBytes is the largest patch or diff cap accepted.
	MaxPatchBytes = 4 << 20

	maxGitOutput   = 16 << 20
	maxStderr      = 64 << 10
	defaultTimeout = 60 * time.Second
	maxRefLen      = 256
	maxFilterLen   = 256
	maxPathLen     = 4096
)

// globalArgs come before every git subcommand. They make output stable and
// stop user config from injecting signatures, colours or external programs.
var globalArgs = []string{
	"-c", "core.quotepath=off",
	"-c", "color.ui=never",
	"-c", "core.fsmonitor=false",
	"-c", "log.showSignature=false",
	"-c", "diff.noprefix=false",
	"-c", "core.pager=cat",
}

var gitEnv = []string{
	"GIT_TERMINAL_PROMPT=0",
	"GIT_OPTIONAL_LOCKS=0",
	"GIT_LITERAL_PATHSPECS=1",
	"GIT_PAGER=cat",
	"PAGER=cat",
	"GCM_INTERACTIVE=never",
}

// capWriter keeps at most max bytes and calls onFull once when more arrive.
type capWriter struct {
	buf       bytes.Buffer
	max       int
	truncated bool
	onFull    func()
}

func (w *capWriter) Write(p []byte) (int, error) {
	room := w.max - w.buf.Len()
	if room >= len(p) {
		w.buf.Write(p)
		return len(p), nil
	}
	if room > 0 {
		w.buf.Write(p[:room])
	}
	if !w.truncated {
		w.truncated = true
		if w.onFull != nil {
			w.onFull()
		}
	}
	return len(p), nil
}

// runGit runs git in repo and returns at most limit bytes of stdout. When the
// output is longer, git is stopped and truncated is true; that is not an error.
func runGit(ctx context.Context, repo string, limit int, args ...string) (out []byte, truncated bool, err error) {
	if strings.TrimSpace(repo) == "" {
		return nil, false, fmt.Errorf("%w: repository directory required", ErrInvalidArgument)
	}
	bin, err := exec.LookPath("git")
	if err != nil {
		return nil, false, ErrGitNotFound
	}
	if limit <= 0 || limit > maxGitOutput {
		limit = maxGitOutput
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancelT context.CancelFunc
		ctx, cancelT = context.WithTimeout(ctx, defaultTimeout)
		defer cancelT()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	full := append(append([]string{}, globalArgs...), args...)
	cmd := exec.CommandContext(ctx, bin, full...)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), gitEnv...)
	stdout := &capWriter{max: limit, onFull: cancel}
	stderr := &capWriter{max: maxStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	runErr := cmd.Run()
	if stdout.truncated {
		return stdout.buf.Bytes(), true, nil
	}
	if runErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, false, fmt.Errorf("git %s: %w", subcommand(args), ctxErr)
		}
		msg := strings.TrimSpace(stderr.buf.String())
		if msg == "" {
			msg = runErr.Error()
		}
		return nil, false, fmt.Errorf("git %s: %s", subcommand(args), msg)
	}
	return stdout.buf.Bytes(), false, nil
}

func subcommand(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

func gitText(ctx context.Context, repo string, args ...string) (string, error) {
	out, _, err := runGit(ctx, repo, 0, args...)
	return strings.TrimSpace(string(out)), err
}

// CleanPath validates a repository-relative path and returns it with forward
// slashes. It rejects empty, absolute and parent-escaping paths and any
// control character, so the result is always safe to pass after "--".
func CleanPath(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("%w: path required", ErrInvalidArgument)
	}
	if len(p) > maxPathLen {
		return "", fmt.Errorf("%w: path too long", ErrInvalidArgument)
	}
	if !utf8.ValidString(p) {
		return "", fmt.Errorf("%w: path is not valid UTF-8", ErrInvalidArgument)
	}
	for _, r := range p {
		if r == 0 || unicode.IsControl(r) {
			return "", fmt.Errorf("%w: path contains a control character", ErrInvalidArgument)
		}
	}
	s := strings.ReplaceAll(p, `\`, "/")
	if strings.HasPrefix(s, "/") || filepath.IsAbs(p) || filepath.VolumeName(p) != "" || hasDriveLetter(s) {
		return "", fmt.Errorf("%w: path must be relative to the repository: %q", ErrInvalidArgument, p)
	}
	for _, part := range strings.Split(s, "/") {
		if part == ".." {
			return "", fmt.Errorf("%w: path must not contain '..': %q", ErrInvalidArgument, p)
		}
	}
	s = path.Clean(s)
	if s == "." || s == "" {
		return "", fmt.Errorf("%w: path required", ErrInvalidArgument)
	}
	return s, nil
}

func hasDriveLetter(s string) bool {
	return len(s) >= 2 && s[1] == ':' && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z'))
}

// ValidateRef checks a revision, branch, tag or range ("a..b"). It rejects a
// leading '-', whitespace and control characters, so the value can never be
// read as a git option. Empty is allowed and means "the default".
func ValidateRef(ref string) error {
	if ref == "" {
		return nil
	}
	if len(ref) > maxRefLen {
		return fmt.Errorf("%w: ref too long", ErrInvalidArgument)
	}
	if strings.HasPrefix(ref, "-") {
		return fmt.Errorf("%w: ref must not start with '-': %q", ErrInvalidArgument, ref)
	}
	if !utf8.ValidString(ref) {
		return fmt.Errorf("%w: ref is not valid UTF-8", ErrInvalidArgument)
	}
	for _, r := range ref {
		if r == 0 || unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("%w: ref contains whitespace or a control character: %q", ErrInvalidArgument, ref)
		}
	}
	return nil
}

// validateFilter checks a free-text filter (author, grep, since). These are
// always passed as "--flag=value", so only control characters matter.
func validateFilter(name, v string) error {
	if len(v) > maxFilterLen {
		return fmt.Errorf("%w: %s too long", ErrInvalidArgument, name)
	}
	for _, r := range v {
		if r == 0 || unicode.IsControl(r) {
			return fmt.Errorf("%w: %s contains a control character", ErrInvalidArgument, name)
		}
	}
	return nil
}

// truncateText cuts s to at most max bytes at a line boundary when one is
// close, and never inside a UTF-8 sequence.
func truncateText(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	cut := s[:max]
	if i := strings.LastIndexByte(cut, '\n'); i >= max/2 {
		cut = cut[:i+1]
	}
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut, true
}

func patchLimit(n int) (limit int, none bool) {
	switch {
	case n < 0:
		return 0, true
	case n == 0:
		return DefaultPatchBytes, false
	case n > MaxPatchBytes:
		return MaxPatchBytes, false
	}
	return n, false
}

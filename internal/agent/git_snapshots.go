package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Session git snapshots.
//
// A session CheckpointManager (NewSessionCheckpointManager) records each
// snapshot as a commit object under refs/overkill/snapshots/<session>/ in the
// workspace's own repository. The commit's tree is the whole working tree
// (tracked and untracked files, honouring .gitignore), built in a private
// index file under <git-dir>/overkill/, and its parent is HEAD so `git show`
// gives the diff against the branch. HEAD, the current branch, the user's
// index and their stash are never modified; snapshots are invisible to
// `git log` on any branch.
//
// Rollback writes a snapshot's files back into the working tree and deletes
// files the snapshot did not have. It first snapshots the current state, so
// every rollback can itself be rolled back.

// ErrNotGitRepository is returned by session snapshots outside a git work tree.
var ErrNotGitRepository = errors.New("not a git repository")

const sessionSnapshotRefRoot = "refs/overkill/snapshots/"

var snapshotRefUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// NewSessionCheckpointManager returns a CheckpointManager whose snapshots live
// under refs/overkill/snapshots/<sessionID>/ and never commit to the user's
// branch. keep bounds how many snapshots the session retains (<=0 keeps all).
// auto enables AutoSnapshot (the automatic pre-tool snapshot).
func NewSessionCheckpointManager(workDir, sessionID string, keep int, auto bool) *CheckpointManager {
	name := strings.Trim(snapshotRefUnsafe.ReplaceAllString(sessionID, "-"), ".-")
	if name == "" {
		name = "default"
	}
	cm := &CheckpointManager{workDir: workDir, refPrefix: sessionSnapshotRefRoot + name + "/", sessionID: sessionID, keep: keep}
	cm.auto.Store(auto)
	return cm
}

// SessionMode reports whether snapshots use hidden refs (true) or commit on
// HEAD (the legacy NewCheckpointManager behaviour).
func (cm *CheckpointManager) SessionMode() bool { return cm != nil && cm.refPrefix != "" }

// RefPrefix returns the hidden ref namespace of a session manager.
func (cm *CheckpointManager) RefPrefix() string { return cm.refPrefix }

// AutoEnabled reports whether automatic pre-tool snapshots are on.
func (cm *CheckpointManager) AutoEnabled() bool { return cm != nil && cm.auto.Load() }

// SetAuto switches automatic pre-tool snapshots on or off (live).
func (cm *CheckpointManager) SetAuto(on bool) { cm.auto.Store(on) }

// SetKeep changes how many snapshots the session retains (<=0 keeps all).
func (cm *CheckpointManager) SetKeep(keep int) {
	cm.mu.Lock()
	cm.keep = keep
	cm.mu.Unlock()
}

// AutoSnapshot records a snapshot before a file-changing tool call when
// automatic snapshots are on, the workspace is a git repository and the
// working tree differs from the latest snapshot. created reports whether a
// new snapshot was written.
func (cm *CheckpointManager) AutoSnapshot(ctx context.Context, reason string) (snap Snapshot, created bool, err error) {
	if !cm.SessionMode() || !cm.auto.Load() {
		return Snapshot{}, false, nil
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	snap, created, err = cm.refSnapshot(ctx, reason, false)
	if errors.Is(err, ErrNotGitRepository) {
		return Snapshot{}, false, nil
	}
	return snap, created, err
}

// SnapshotContext records a named snapshot even when the tree is unchanged.
func (cm *CheckpointManager) SnapshotContext(ctx context.Context, name string) (Snapshot, error) {
	if !cm.SessionMode() {
		hash, err := cm.Snapshot(name)
		return Snapshot{Hash: hash, Message: "checkpoint: " + name}, err
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	snap, _, err := cm.refSnapshot(ctx, name, true)
	return snap, err
}

// RollbackTo restores the snapshot named by target: a zero-based index in
// the newest-first listing, or a commit hash prefix (at least 4 characters)
// of one of this session's snapshots.
func (cm *CheckpointManager) RollbackTo(ctx context.Context, target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		target = "0"
	}
	if !cm.SessionMode() {
		n, err := strconv.Atoi(target)
		if err != nil {
			return "", fmt.Errorf("checkpoint index must be a number")
		}
		return cm.RollbackContext(ctx, n)
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	snaps, err := cm.refList(ctx)
	if err != nil {
		return "", err
	}
	if len(snaps) == 0 {
		return "", fmt.Errorf("no snapshots in this session yet; use /snapshot [name] to take one")
	}
	var chosen *Snapshot
	if n, convErr := strconv.Atoi(target); convErr == nil && len(target) < 4 {
		if n < 0 || n >= len(snaps) {
			return "", fmt.Errorf("snapshot index %d out of range: %d snapshot(s)", n, len(snaps))
		}
		chosen = &snaps[n]
	} else {
		lower := strings.ToLower(target)
		if len(lower) < 4 || strings.Trim(lower, "0123456789abcdef") != "" {
			return "", fmt.Errorf("snapshot %q: use a list number or a commit hash prefix of at least 4 characters", target)
		}
		for i := range snaps {
			if strings.HasPrefix(snaps[i].Hash, lower) {
				if chosen != nil {
					return "", fmt.Errorf("snapshot prefix %q is ambiguous", target)
				}
				chosen = &snaps[i]
			}
		}
		if chosen == nil {
			return "", fmt.Errorf("snapshot %q is not one of this session's snapshots", target)
		}
	}
	return cm.refRollback(ctx, *chosen)
}

// refPaths resolves the work tree root, git dir, private index path and the
// chat folder's path inside the repository (prefix: "" at the top level,
// otherwise ending in "/"). Snapshots re-read and rollbacks restore the chat
// folder only, so a chat opened on a subdirectory never touches the rest of
// the repository.
func (cm *CheckpointManager) refPaths(ctx context.Context) (top, gitDir, index, prefix string, err error) {
	out, err := cm.gitIn(ctx, cm.workDir, nil, "rev-parse", "--show-toplevel", "--absolute-git-dir", "--show-prefix")
	if err != nil {
		return "", "", "", "", fmt.Errorf("%w (or git is not installed): %s", ErrNotGitRepository, cm.workDir)
	}
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) == "" {
		return "", "", "", "", fmt.Errorf("%w: %s (bare repository or no work tree)", ErrNotGitRepository, cm.workDir)
	}
	top, gitDir = filepath.FromSlash(strings.TrimSpace(lines[0])), filepath.FromSlash(strings.TrimSpace(lines[1]))
	if len(lines) > 2 {
		prefix = strings.TrimSpace(lines[2])
	}
	name := strings.TrimSuffix(strings.TrimPrefix(cm.refPrefix, sessionSnapshotRefRoot), "/")
	index = filepath.Join(gitDir, "overkill", "snapshot-"+name+".index")
	return top, gitDir, index, prefix, nil
}

// subtree returns the tree id of prefix inside commit, or "" when the commit
// has no such directory. With an empty prefix it is the commit's root tree.
func (cm *CheckpointManager) subtree(ctx context.Context, top, commit, prefix string) string {
	out, err := cm.gitIn(ctx, top, nil, "rev-parse", "--verify", "-q", commit+":"+strings.TrimSuffix(prefix, "/"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// refSnapshot builds the working tree into the private index and records a
// commit under the session ref namespace. Caller holds cm.mu.
func (cm *CheckpointManager) refSnapshot(ctx context.Context, name string, force bool) (Snapshot, bool, error) {
	top, gitDir, index, _, err := cm.refPaths(ctx)
	if err != nil {
		return Snapshot{}, false, err
	}
	if err := os.MkdirAll(filepath.Dir(index), 0o755); err != nil {
		return Snapshot{}, false, fmt.Errorf("snapshot index directory: %w", err)
	}
	if _, statErr := os.Stat(index); os.IsNotExist(statErr) {
		// Seed from the user's index so the first `git add` reuses its stat
		// cache instead of hashing every file. The user's index is only read.
		_ = copyFileIfExists(filepath.Join(gitDir, "index"), index)
	}
	env := []string{"GIT_INDEX_FILE=" + index}
	// Run from the chat folder, so "." re-reads that folder only; the rest
	// of the tree keeps the entries the private index was seeded with.
	if _, err := cm.gitIn(ctx, cm.workDir, env, "add", "-A", "--ignore-errors", "--", "."); err != nil {
		// A file locked or vanishing mid-scan must not lose the snapshot.
		if !strings.Contains(err.Error(), "unable to") && !strings.Contains(err.Error(), "could not") && !strings.Contains(err.Error(), "failed to") {
			return Snapshot{}, false, fmt.Errorf("snapshot: %w", err)
		}
	}
	treeOut, err := cm.gitIn(ctx, top, env, "write-tree")
	if err != nil {
		return Snapshot{}, false, fmt.Errorf("snapshot: %w", err)
	}
	tree := strings.TrimSpace(string(treeOut))
	existing, err := cm.refList(ctx)
	if err != nil {
		return Snapshot{}, false, err
	}
	if !force && len(existing) > 0 && existing[0].Tree == tree {
		return existing[0], false, nil
	}
	args := []string{"commit-tree", tree}
	if head, headErr := cm.gitIn(ctx, top, nil, "rev-parse", "--verify", "-q", "HEAD^{commit}"); headErr == nil {
		args = append(args, "-p", strings.TrimSpace(string(head)))
	}
	message := "checkpoint: " + strings.TrimSpace(strings.ReplaceAll(name, "\n", " "))
	args = append(args, "-m", message)
	identity := []string{"GIT_AUTHOR_NAME=Overkill snapshots", "GIT_AUTHOR_EMAIL=snapshots@overkill.invalid", "GIT_COMMITTER_NAME=Overkill snapshots", "GIT_COMMITTER_EMAIL=snapshots@overkill.invalid"}
	commitOut, err := cm.gitIn(ctx, top, identity, args...)
	if err != nil {
		return Snapshot{}, false, fmt.Errorf("snapshot: %w", err)
	}
	hash := strings.TrimSpace(string(commitOut))
	ref := fmt.Sprintf("%s%019d", cm.refPrefix, time.Now().UnixNano())
	if _, err := cm.gitIn(ctx, top, nil, "update-ref", ref, hash, ""); err != nil {
		return Snapshot{}, false, fmt.Errorf("snapshot: %w", err)
	}
	cm.pruneLocked(ctx, top)
	return Snapshot{Hash: hash, Message: message, Time: time.Now(), Ref: ref, Tree: tree}, true, nil
}

// pruneLocked deletes the oldest refs beyond keep. Best effort.
func (cm *CheckpointManager) pruneLocked(ctx context.Context, top string) {
	if cm.keep <= 0 {
		return
	}
	snaps, err := cm.refList(ctx)
	if err != nil || len(snaps) <= cm.keep {
		return
	}
	for _, s := range snaps[cm.keep:] {
		_, _ = cm.gitIn(ctx, top, nil, "update-ref", "-d", s.Ref, s.Hash)
	}
}

// refList returns this session's snapshots, newest first.
func (cm *CheckpointManager) refList(ctx context.Context) ([]Snapshot, error) {
	if _, err := cm.gitIn(ctx, cm.workDir, nil, "rev-parse", "--git-dir"); err != nil {
		return nil, fmt.Errorf("%w (or git is not installed): %s", ErrNotGitRepository, cm.workDir)
	}
	out, err := cm.gitIn(ctx, cm.workDir, nil, "for-each-ref", "--sort=-refname", "--format=%(refname)%00%(objectname)%00%(tree)%00%(creatordate:iso-strict)%00%(subject)", cm.refPrefix)
	if err != nil {
		return nil, err
	}
	var snaps []Snapshot
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.SplitN(line, "\x00", 5)
		if len(fields) != 5 {
			continue
		}
		ts, _ := time.Parse(time.RFC3339, fields[3])
		snaps = append(snaps, Snapshot{Ref: fields[0], Hash: fields[1], Tree: fields[2], Time: ts, Message: fields[4]})
	}
	return snaps, nil
}

// refRollback writes target's files into the working tree. Caller holds cm.mu.
func (cm *CheckpointManager) refRollback(ctx context.Context, target Snapshot) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	top, gitDir, _, prefix, err := cm.refPaths(ctx)
	if err != nil {
		return "", err
	}
	short := shortHash(target.Hash)
	recovery, _, err := cm.refSnapshot(ctx, "before rollback to "+short, false)
	if err != nil {
		return "", fmt.Errorf("could not save the current state before rolling back, nothing was changed: %w", err)
	}
	if recovery.Tree == target.Tree || (prefix != "" && cm.subtree(ctx, top, recovery.Hash, prefix) == cm.subtree(ctx, top, target.Hash, prefix)) {
		return fmt.Sprintf("The working tree already matches snapshot %s (%s); nothing to restore.", short, strings.TrimPrefix(target.Message, "checkpoint: ")), nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Join(gitDir, "overkill"), "rollback-*.index")
	if err != nil {
		return "", err
	}
	tmpIndex := tmp.Name()
	tmp.Close()
	os.Remove(tmpIndex)
	defer os.Remove(tmpIndex)
	env := []string{"GIT_INDEX_FILE=" + tmpIndex}
	if _, err := cm.gitIn(context.Background(), top, env, "read-tree", target.Hash); err != nil {
		return "", fmt.Errorf("rollback: %w", err)
	}
	partial := func(err error) error {
		return fmt.Errorf("rollback stopped part way; the previous state is snapshot %s (/rollback %s restores it): %w", shortHash(recovery.Hash), shortHash(recovery.Hash), err)
	}
	if prefix == "" {
		if _, err := cm.gitIn(context.Background(), top, env, "checkout-index", "-a", "-f"); err != nil {
			return "", partial(err)
		}
	} else {
		// Only the chat folder: list the snapshot's files under it (paths
		// relative to the folder) and check out just those.
		files, err := cm.gitIn(context.Background(), cm.workDir, env, "ls-files", "-z", "--", ".")
		if err != nil {
			return "", fmt.Errorf("rollback: %w", err)
		}
		if len(files) > 0 {
			if _, err := cm.gitInput(context.Background(), cm.workDir, env, files, "checkout-index", "-f", "-z", "--stdin"); err != nil {
				return "", partial(err)
			}
		}
	}
	diffArgs := []string{"diff-tree", "-r", "-z", "--no-renames", "--name-only", "--diff-filter=A", target.Hash, recovery.Hash}
	if prefix != "" {
		diffArgs = append(diffArgs, "--", prefix)
	}
	added, err := cm.gitIn(context.Background(), top, nil, diffArgs...)
	if err != nil {
		return "", fmt.Errorf("rollback restored the snapshot's files but could not list newer files to remove (snapshot %s holds the previous state): %w", shortHash(recovery.Hash), err)
	}
	removed, kept := 0, 0
	for _, rel := range strings.Split(string(added), "\x00") {
		if rel == "" {
			continue
		}
		path := filepath.Join(top, filepath.FromSlash(rel))
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			kept++
			continue
		}
		removed++
		removeEmptyParents(filepath.Dir(path), top)
	}
	msg := fmt.Sprintf("Restored the working tree to snapshot %s (%s). %d file(s) newer than the snapshot were removed", short, strings.TrimPrefix(target.Message, "checkpoint: "), removed)
	if kept > 0 {
		msg += fmt.Sprintf(", %d could not be removed", kept)
	}
	msg += fmt.Sprintf(". The state before this rollback is snapshot %s; /rollback %s undoes it. HEAD, the branch and the git index were not changed; ignored files were left alone.", shortHash(recovery.Hash), shortHash(recovery.Hash))
	if prefix != "" {
		msg += " Only this chat's folder (" + strings.TrimSuffix(prefix, "/") + ") was restored; the rest of the repository was not touched."
	}
	return msg, nil
}

func (cm *CheckpointManager) gitIn(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return cm.gitInput(ctx, dir, env, nil, args...)
}

// gitInput is gitIn with stdin (nil for none).
func (cm *CheckpointManager) gitInput(ctx context.Context, dir string, env []string, stdin []byte, args ...string) ([]byte, error) {
	full := append([]string{"-c", "core.quotepath=false", "-c", "core.hooksPath=", "-c", "core.fsmonitor=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"), env...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			stderr = strings.TrimSpace(string(exit.Stderr))
		}
		return out, fmt.Errorf("git %s: %s: %w", args[0], stderr, err)
	}
	return out, nil
}

func shortHash(hash string) string {
	if len(hash) > 10 {
		return hash[:10]
	}
	return hash
}

func copyFileIfExists(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	return out.Close()
}

func removeEmptyParents(dir, top string) {
	top = filepath.Clean(top)
	for dir = filepath.Clean(dir); dir != top && strings.HasPrefix(dir, top+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			return
		}
	}
}

// handleSnapshotCommand runs /snapshot [name], /snapshots and /rollback [N|hash].
func (a *Agent) handleSnapshotCommand(ctx context.Context, cmd *SlashCommand) string {
	a.mu.RLock()
	cm := a.checkpointManager
	a.mu.RUnlock()
	if cm == nil {
		return "⚠️ Git snapshots are not available in this session (no snapshot manager is wired by this client)."
	}
	rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(cmd.Raw), strings.Fields(cmd.Raw)[0]))
	switch cmd.Command {
	case "snapshot":
		name := rest
		if name == "" {
			name = "manual " + time.Now().Format("2006-01-02 15:04:05")
		}
		snap, err := cm.SnapshotContext(ctx, name)
		if err != nil {
			return "⚠️ Snapshot failed: " + err.Error()
		}
		where := "on the current branch"
		if cm.SessionMode() {
			where = "under " + cm.RefPrefix() + " (your branch is untouched)"
		}
		return fmt.Sprintf("📸 **Snapshot saved** `%s` %s — %s. `/rollback %s` restores it.", shortHash(snap.Hash), where, strings.TrimPrefix(snap.Message, "checkpoint: "), shortHash(snap.Hash))
	case "snapshots":
		list, err := cm.FormatSnapshots()
		if err != nil {
			return "⚠️ Could not list snapshots: " + err.Error()
		}
		if cm.SessionMode() {
			state := "on"
			if !cm.AutoEnabled() {
				state = "off (git_snapshots.enabled = false)"
			}
			list += "\nAutomatic snapshots before file-changing tools: " + state + "."
		}
		return "📸 " + list
	default: // rollback
		if a.configuredReadonly.Load() {
			return "🔒 Configured read-only mode prevents rolling back files."
		}
		result, err := cm.RollbackTo(ctx, rest)
		if err != nil {
			return "⚠️ Rollback failed: " + err.Error()
		}
		return "⏪ " + result
	}
}

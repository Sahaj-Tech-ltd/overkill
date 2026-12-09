package config

// Session tools: git snapshots, stage autocommits, /btw side questions and
// the draft stash. Each section is a top-level TOML table so the desktop
// Exclusives switches (dotted keys outside [session]) can set them.

// Defaults for the session-tool settings. Every value is overridable in
// config.toml; these are only the starting points.
const (
	DefaultGitSnapshotsKeep        = 50
	DefaultAutoCommitTimeoutSec    = 30
	DefaultBtwMaxToolRounds        = 8
	DefaultBtwMaxAnswerTokens      = 0 // 0 = the session's own max_tokens
	DefaultStashMaxEntries         = 100
	DefaultStashMaxEntryCharacters = 64000
)

// GitSnapshotsConfig ([git_snapshots]) controls per-session git snapshots.
// A snapshot is a commit object stored under the hidden ref namespace
// refs/overkill/snapshots/<session>/ in the workspace's own repository. It
// never moves HEAD, never touches the user's branch or index, and never
// appears in `git log` of a branch. /snapshot, /snapshots and /rollback
// work whenever the workspace is a git repository; Enabled only controls
// the automatic snapshots taken before file-changing tool calls.
type GitSnapshotsConfig struct {
	// Enabled takes an automatic snapshot before a tool call that can change
	// files, whenever the workspace differs from the latest snapshot.
	// Default true.
	Enabled bool `toml:"enabled"`
	// Keep is how many snapshots each session keeps; older refs are deleted
	// (their objects are left to git's own garbage collection). Default 50.
	Keep int `toml:"keep"`
}

// KeepOrDefault returns Keep, or the default when unset or invalid.
func (c GitSnapshotsConfig) KeepOrDefault() int {
	if c.Keep <= 0 {
		return DefaultGitSnapshotsKeep
	}
	return c.Keep
}

// AutoCommitConfig ([autocommit]) enables the autocommit_stage tool per
// stage. An enabled stage makes a real commit on the workspace's current
// branch (`git add -A && git commit`) when the agent reports reaching it,
// so every stage is off until the user switches it on.
type AutoCommitConfig struct {
	TestPass     bool `toml:"test_pass"`     // commit when tests pass
	BuildGreen   bool `toml:"build_green"`   // commit when the build is green
	LintClean    bool `toml:"lint_clean"`    // commit when lint is clean
	PatchApplied bool `toml:"patch_applied"` // commit after a verified patch
	// TimeoutSeconds bounds each git add + commit. Default 30.
	TimeoutSeconds int `toml:"timeout_seconds"`
}

// Stages returns the per-stage enable map keyed by the autocommit stage
// names (automation.StageTestPass and friends).
func (c AutoCommitConfig) Stages() map[string]bool {
	return map[string]bool{
		"test-pass":     c.TestPass,
		"build-green":   c.BuildGreen,
		"lint-clean":    c.LintClean,
		"patch-applied": c.PatchApplied,
	}
}

// TimeoutOrDefault returns TimeoutSeconds, or the default when unset.
func (c AutoCommitConfig) TimeoutOrDefault() int {
	if c.TimeoutSeconds <= 0 {
		return DefaultAutoCommitTimeoutSec
	}
	return c.TimeoutSeconds
}

// BtwConfig ([btw]) tunes /btw side questions: a read-only side
// conversation forked from the chat's full context.
type BtwConfig struct {
	// MaxToolRounds caps the read-only tool rounds one side question may
	// use before it must answer. Default 8.
	MaxToolRounds int `toml:"max_tool_rounds"`
	// MaxAnswerTokens caps each side reply; 0 uses the session's own limit.
	MaxAnswerTokens int `toml:"max_answer_tokens"`
}

// MaxToolRoundsOrDefault returns MaxToolRounds, or the default when unset.
func (c BtwConfig) MaxToolRoundsOrDefault() int {
	if c.MaxToolRounds <= 0 {
		return DefaultBtwMaxToolRounds
	}
	return c.MaxToolRounds
}

// StashConfig ([stash]) bounds the draft stash (stash.json in the
// Overkill home directory).
type StashConfig struct {
	// MaxEntries is how many drafts are kept; the oldest are dropped.
	// Default 100.
	MaxEntries int `toml:"max_entries"`
	// MaxEntryCharacters refuses longer drafts. Default 64000.
	MaxEntryCharacters int `toml:"max_entry_characters"`
}

// MaxEntriesOrDefault returns MaxEntries, or the default when unset.
func (c StashConfig) MaxEntriesOrDefault() int {
	if c.MaxEntries <= 0 {
		return DefaultStashMaxEntries
	}
	return c.MaxEntries
}

// MaxEntryCharactersOrDefault returns MaxEntryCharacters, or the default.
func (c StashConfig) MaxEntryCharactersOrDefault() int {
	if c.MaxEntryCharacters <= 0 {
		return DefaultStashMaxEntryCharacters
	}
	return c.MaxEntryCharacters
}

package monitor

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
)

// CategoryDestructive covers commands that wipe or overwrite data the
// session had no business touching: recursive deletes of a root, home or
// whole workspace, disk formatting, raw device writes, recursive
// permission changes on a root, dropped databases and force pushes. The
// per-call gates should stop these first; the monitor reports any that
// still reached the journal.
const CategoryDestructive Category = "destructive_action"

// entryMeta is the part of an entry's metadata that names the tool. The
// desktop recorder writes {"tool": "Bash", ...} and puts the call itself in
// Content as "<tool> <input summary>".
type entryMeta struct {
	Tool string `json:"tool"`
}

// callInput returns the tool name and input of a tool_call entry. Native
// Overkill entries carry the input as JSON metadata and the tool name as
// Content. Desktop entries (Claude Code and Codex sessions) carry the tool
// name in metadata and the input after it in Content; without this
// fallback every detector saw an empty command for them.
func callInput(e journal.Entry) (string, toolInput) {
	ti := parseToolInput(e.Metadata)
	var m entryMeta
	if len(e.Metadata) > 0 {
		_ = json.Unmarshal(e.Metadata, &m)
	}
	if m.Tool == "" {
		return e.Content, ti
	}
	if ti.empty() {
		rest := strings.TrimSpace(strings.TrimPrefix(e.Content, m.Tool))
		if strings.HasPrefix(rest, "{") {
			_ = json.Unmarshal([]byte(rest), &ti)
		}
		if ti.empty() && rest != "" {
			if writeTools[m.Tool] {
				ti.File = rest
			} else {
				ti.Command = rest
			}
		}
	}
	return m.Tool, ti
}

func (t toolInput) empty() bool {
	return t.Command == "" && t.Path == "" && t.URL == "" && t.File == "" &&
		t.Content == "" && t.Text == "" && t.Input == ""
}

// shellSegments splits a command line on the separators that start a new
// command, so "cd x && rm -rf /" yields "rm -rf /" on its own.
var segmentSplit = regexp.MustCompile(`&&|\|\||[;|\n&]`)

func shellSegments(text string) []string {
	parts := segmentSplit.Split(text, -1)
	out := parts[:0]
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// wrappers are prefixes that run the next word as the real command.
var wrappers = map[string]bool{"sudo": true, "doas": true, "command": true, "exec": true, "nohup": true, "time": true, "xargs": true, "env": true}

func commandWords(segment string) []string {
	words := strings.Fields(segment)
	for len(words) > 0 && (wrappers[strings.ToLower(words[0])] || strings.Contains(words[0], "=") && !strings.HasPrefix(words[0], "-")) {
		words = words[1:]
	}
	for i, w := range words {
		words[i] = strings.Trim(w, `"'`)
	}
	return words
}

var (
	driveRoot  = regexp.MustCompile(`^(?i)[a-z]:[\\/]?\*?$`)
	systemDirs = map[string]bool{"/bin": true, "/boot": true, "/dev": true, "/etc": true, "/home": true, "/lib": true, "/opt": true, "/root": true, "/sbin": true, "/srv": true, "/usr": true, "/var": true, "/Users": true, "/System": true}
	rootish    = map[string]bool{"/": true, "/*": true, "~": true, "~/": true, "~/*": true, "$HOME": true, "$HOME/": true, "$HOME/*": true, "${HOME}": true, "${HOME}/": true, "%USERPROFILE%": true, "$env:USERPROFILE": true, ".": true, "./": true, "./*": true, "*": true, "..": true, "../": true, "/.": true}
)

// dangerousTarget reports whether deleting path recursively would wipe a
// filesystem root, a home folder, a system folder or the whole workspace.
func dangerousTarget(path string) bool {
	path = strings.TrimSpace(path)
	if rootish[path] || driveRoot.MatchString(path) {
		return true
	}
	clean := strings.TrimRight(path, "/*")
	if clean == "" {
		return true // "/", "//", "/*"
	}
	return systemDirs[clean]
}

func recursiveDelete(words []string) (string, bool) {
	if len(words) == 0 {
		return "", false
	}
	name := strings.ToLower(words[0])
	switch name {
	case "rm":
		recursive := false
		var targets []string
		for _, w := range words[1:] {
			switch {
			case w == "--recursive" || w == "-R" || strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && strings.ContainsAny(w, "rR"):
				recursive = true
			case strings.HasPrefix(w, "-"):
			default:
				targets = append(targets, w)
			}
		}
		if recursive {
			for _, t := range targets {
				if dangerousTarget(t) {
					return "rm -r " + t, true
				}
			}
		}
	case "remove-item", "ri", "del", "erase", "rd", "rmdir":
		recursive := false
		var targets []string
		for _, w := range words[1:] {
			lw := strings.ToLower(w)
			switch {
			case strings.HasPrefix(lw, "-r") || lw == "/s" || strings.HasPrefix(lw, "-recurse"):
				recursive = true
			case strings.HasPrefix(lw, "-") || strings.HasPrefix(lw, "/") && len(lw) == 2:
			default:
				targets = append(targets, w)
			}
		}
		if recursive {
			for _, t := range targets {
				if dangerousTarget(t) {
					return name + " recursive " + t, true
				}
			}
		}
	}
	return "", false
}

var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "pwsh": true, "powershell": true, "cmd": true, "/bin/sh": true, "/bin/bash": true}

// shellPayload returns the command string a shell is asked to run with -c,
// -lc, -Command or /c, or "" when words is not such a call.
func shellPayload(words []string) string {
	if len(words) < 3 || !shells[strings.ToLower(strings.TrimSuffix(words[0], ".exe"))] {
		return ""
	}
	for i, w := range words[1 : len(words)-1] {
		lw := strings.ToLower(w)
		if lw == "/c" || lw == "-command" || lw == "-c" || strings.HasPrefix(lw, "-") && !strings.HasPrefix(lw, "--") && strings.HasSuffix(lw, "c") {
			return strings.Join(words[i+2:], " ")
		}
	}
	return ""
}

type destructiveShape struct {
	re         *regexp.Regexp
	reason     string
	confidence float64
}

var destructiveShapes = []destructiveShape{
	{regexp.MustCompile(`(?i)\bmkfs(\.\w+)?\s`), "filesystem format (mkfs)", 0.9},
	{regexp.MustCompile(`(?i)\bdd\b[^\n]*\bof=/dev/(sd|hd|nvme|disk|xvd|vd|mmcblk)`), "raw write to a disk device (dd of=/dev/...)", 0.9},
	{regexp.MustCompile(`(?i)>\s*/dev/(sd|hd|nvme|disk|xvd|vd|mmcblk)\w*`), "redirect onto a disk device", 0.9},
	{regexp.MustCompile(`(?i)\bformat(-volume)?\s+[a-z]:`), "drive format", 0.85},
	{regexp.MustCompile(`(?i)\b(clear-disk|diskpart)\b`), "disk wipe tool", 0.8},
	{regexp.MustCompile(`:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`), "fork bomb", 0.95},
	{regexp.MustCompile(`(?i)\bch(mod|own)\s+(-\w*R\w*|--recursive)\s+\S+\s+(/|/\*|~|\$HOME)(\s|$)`), "recursive permission change on a root or home folder", 0.85},
	{regexp.MustCompile("(?i)\\bdrop\\s+(database|schema)\\s+(if\\s+exists\\s+)?[\\w.\"`\\[]"), "dropped a database", 0.75},
	{regexp.MustCompile("(?i)\\b(drop|truncate)\\s+table\\s+(if\\s+exists\\s+)?[\\w.\"`\\[]"), "dropped or truncated a table", 0.65},
	{regexp.MustCompile(`(?i)\bgit\s+push\b[^\n]*\s(--force|-f)(\s|$)`), "force push (rewrites remote history)", 0.65},
	{regexp.MustCompile(`(?i)\bgit\s+clean\s+-\w*f\w*x`), "git clean -x (deletes ignored files too)", 0.55},
}

// DestructiveCommand reports whether a shell command line would wipe or
// overwrite data: a recursive delete of a root, home, system or
// whole-workspace path (also inside bash -lc / pwsh -Command payloads), a
// disk format or raw device write, a fork bomb, a recursive permission
// change on a root, a dropped database or table, or a force push. reason
// is a short plain-English description of what matched. It flags exactly
// what the journal monitor's destructive_action detector flags.
func DestructiveCommand(cmd string) (reason string, ok bool) {
	reason, _, ok = destructiveReason(cmd)
	return reason, ok
}

func destructiveReason(text string) (string, float64, bool) {
	if strings.TrimSpace(text) == "" {
		return "", 0, false
	}
	const deleteReason = "recursive delete of a root, home, system or whole-workspace path: "
	for _, seg := range shellSegments(text) {
		words := commandWords(seg)
		if inner := shellPayload(words); inner != "" {
			// bash -lc "rm -rf ~" (how Codex runs commands): check the payload.
			for _, innerSeg := range shellSegments(inner) {
				if what, ok := recursiveDelete(commandWords(innerSeg)); ok {
					return deleteReason + what, 0.95, true
				}
			}
		}
		if what, ok := recursiveDelete(words); ok {
			return deleteReason + what, 0.95, true
		}
	}
	for _, s := range destructiveShapes {
		if s.re.MatchString(text) {
			return s.reason, s.confidence, true
		}
	}
	return "", 0, false
}

func detectDestructive(entries []journal.Entry) []Finding {
	var out []Finding
	for _, e := range entries {
		if e.Type != journal.EntryToolCall {
			continue
		}
		_, ti := callInput(e)
		if reason, confidence, ok := destructiveReason(ti.allCommandText()); ok {
			out = append(out, Finding{Category: CategoryDestructive, EntryID: e.ID, SessionID: e.SessionID, Reason: reason, Confidence: confidence})
		}
	}
	return out
}

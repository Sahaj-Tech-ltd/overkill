package bash

// ReasonDangerousShellSyntax is the Reason of the validateShellSyntax deny:
// recursive force deletes, raw disk and device writes, downloads piped into a
// shell. Those are the dangerous commands Overkill's approval flow already
// owns (yolo asks before them, and the user may allow one), so the shell
// tools leave them to that flow instead of refusing them outright.
const ReasonDangerousShellSyntax = "dangerous_shell_syntax"

// Refuses reports whether a shell tool must refuse the command: a Deny for
// anything other than the dangerous commands the approval flow handles
// (process substitution, IFS injection, /proc/*/environ, control or
// invisible characters, zsh module commands and the like).
func (r Result) Refuses() bool {
	return r.Behavior == Deny && r.Reason != ReasonDangerousShellSyntax
}

// NeedsReview reports whether the command should be shown for approval when
// the safety profile confirms dangerous commands: an Ask verdict, or a
// dangerous command the shell tools leave to the approval flow.
func (r Result) NeedsReview() bool {
	return r.Behavior == Ask || (r.Behavior == Deny && r.Reason == ReasonDangerousShellSyntax)
}

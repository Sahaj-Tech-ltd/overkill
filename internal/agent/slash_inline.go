// Package agent — inline slash commands: /deepplan, /variant and /diff.
//
// Unlike the mode commands in slash_commands.go these do real work (walk the
// project, call several models, run git) and need the turn's context, so
// they are dispatched by handleSlashCommandContext. Each returns Markdown
// that every client can show; the desktop additionally recognises the
// "#### Variant N:" sections and ```diff fences and lays them out side by
// side.
package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// SetCommandsConfig applies the [commands] config section (limits for
// /deepplan, /variant and /diff). Zero values keep the defaults.
func (a *Agent) SetCommandsConfig(c config.CommandsConfig) {
	a.mu.Lock()
	a.commandsCfg = c.Normalized()
	a.mu.Unlock()
}

func (a *Agent) commandsConfig() config.CommandsConfig {
	a.mu.RLock()
	c := a.commandsCfg
	a.mu.RUnlock()
	return c.Normalized()
}

// commandWorkspace is the folder inline commands act on: the session
// workspace, else the process working directory.
func (a *Agent) commandWorkspace() string {
	a.mu.RLock()
	ws := a.mentionWorkspace
	a.mu.RUnlock()
	if strings.TrimSpace(ws) != "" {
		return ws
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return ""
}

// slashRest returns the raw text after the first n words of a slash command,
// keeping case, spacing and newlines (ParseSlashCommand lowercases and
// re-joins its fields, which would corrupt prompts and paths).
func slashRest(raw string, n int) string {
	rest := strings.TrimSpace(raw)
	for i := 0; i < n; i++ {
		rest = strings.TrimLeft(rest, " \t\r\n")
		end := strings.IndexAny(rest, " \t\r\n")
		if end < 0 {
			return ""
		}
		rest = rest[end:]
	}
	return strings.TrimSpace(rest)
}

// handleSlashCommandContext is the entry point used by Run and Stream. It
// handles the inline commands and delegates the rest to handleSlashCommand.
func (a *Agent) handleSlashCommandContext(ctx context.Context, cmd *SlashCommand) (string, bool) {
	if cmd == nil {
		return "", false
	}
	switch {
	case cmd.Command == "deepplan":
		return a.handleDeepPlan(ctx, slashRest(cmd.Raw, 1)), true
	case cmd.Command == "plan" && cmd.SubCmd == "deep":
		return a.handleDeepPlan(ctx, slashRest(cmd.Raw, 2)), true
	case cmd.Command == "variant":
		return a.handleVariant(ctx, slashRest(cmd.Raw, 1)), true
	case cmd.Command == "diff":
		return a.handleDiff(ctx, slashRest(cmd.Raw, 1)), true
	}
	return a.handleSlashCommandCtx(ctx, cmd)
}

// ── /deepplan ──────────────────────────────────────────────────────────────

// DeepPlan runs the DeepPlanner on root (relative paths resolve against the
// session workspace; empty means the workspace itself) with the configured
// timeout. It does not touch the conversation.
func (a *Agent) DeepPlan(ctx context.Context, root string) (*PlanOutput, error) {
	return RunDeepPlan(ctx, a.commandWorkspace(), root, a.commandsConfig())
}

// RunDeepPlan is DeepPlan without an agent, for callers (the plan.deep RPC)
// that only know the session folder.
func RunDeepPlan(ctx context.Context, workspace, root string, cfg config.CommandsConfig) (*PlanOutput, error) {
	cfg = cfg.Normalized()
	target := strings.TrimSpace(root)
	switch {
	case target == "":
		target = workspace
	case !filepath.IsAbs(target) && workspace != "":
		target = filepath.Join(workspace, target)
	}
	if strings.TrimSpace(target) == "" {
		return nil, fmt.Errorf("deepplan: no workspace folder; choose one or pass a path")
	}
	dp := NewDeepPlanner(nil, target)
	dp.Timeout = time.Duration(cfg.DeepPlanTimeoutSec) * time.Second
	return dp.Run(ctx)
}

func (a *Agent) handleDeepPlan(ctx context.Context, root string) string {
	out, err := a.DeepPlan(ctx, root)
	if err != nil {
		return "⚠️ Deep plan failed: " + err.Error()
	}
	return FormatDeepPlanReport(out)
}

// FormatDeepPlanReport is the chat text for a finished deep plan.
func FormatDeepPlanReport(out *PlanOutput) string {
	if out == nil {
		return "⚠️ Deep plan produced no output."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "📐 **Deep plan written** for `%s` — %d phases in %s.\n\n", out.Title, len(out.Phases), out.Elapsed.Round(10*time.Millisecond))
	fmt.Fprintf(&b, "- Plan: `%s`\n", out.PlanPath)
	fmt.Fprintf(&b, "- Architecture diagram (Mermaid): `%s`\n", out.DiagramPath)
	if out.HTMLPath != "" {
		fmt.Fprintf(&b, "- Rendered HTML: `%s`\n", out.HTMLPath)
	} else {
		b.WriteString("- Rendered HTML: not written (rendering failed; the Markdown plan is complete)\n")
	}
	b.WriteString("\nThe plan comes from a static read of the project (folders, entrypoints, dependencies, interfaces); no model was called. ")
	fmt.Fprintf(&b, "Run `/build %s` to execute it, or `/plan view` to list rendered plans.", out.PlanPath)
	return b.String()
}

// ── /variant ───────────────────────────────────────────────────────────────

// VariantUsage is shown when /variant is used without models or a prompt.
const VariantUsage = "Usage: `/variant <model> <model>… -- <prompt>` — runs the prompt on each model of the current provider and shows the answers side by side with their cost."

// ParseVariantArgs splits "m1 m2,m3 -- prompt" into models and prompt.
func ParseVariantArgs(rest string) (models []string, prompt string, err error) {
	idx := -1
	for _, sep := range []string{" -- ", "\n-- ", " --\n", "\n--\n"} {
		if i := strings.Index(rest, sep); i >= 0 && (idx < 0 || i < idx) {
			idx = i
		}
	}
	var head string
	switch {
	case idx >= 0:
		head, prompt = rest[:idx], strings.TrimSpace(rest[idx+3:])
	case strings.HasPrefix(rest, "-- "):
		head, prompt = "", strings.TrimSpace(rest[3:])
	case strings.HasSuffix(rest, " --") || rest == "--":
		head = strings.TrimSuffix(rest, "--")
	default:
		return nil, "", fmt.Errorf("separate the models from the prompt with --")
	}
	seen := map[string]bool{}
	for _, field := range strings.FieldsFunc(head, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' }) {
		if !seen[field] {
			seen[field] = true
			models = append(models, field)
		}
	}
	if len(models) == 0 {
		return nil, "", fmt.Errorf("name at least one model before --")
	}
	if prompt == "" {
		return nil, "", fmt.Errorf("write the prompt after --")
	}
	return models, prompt, nil
}

func (a *Agent) handleVariant(ctx context.Context, rest string) string {
	models, prompt, err := ParseVariantArgs(rest)
	if err != nil {
		return "⚠️ " + err.Error() + ".\n\n" + VariantUsage
	}
	if limit := a.commandsConfig().VariantMaxModels; len(models) > limit {
		return fmt.Sprintf("⚠️ /variant compares at most %d models at a time (commands.variant_max_models); you named %d.", limit, len(models))
	}
	results, err := a.RunVariants(ctx, prompt, models)
	if err != nil {
		return "⚠️ Model comparison failed: " + err.Error()
	}
	return FormatVariantReport(results)
}

// FormatVariantReport renders the comparison: a summary table, then one
// "#### Variant N: <model>" section per answer (the desktop lays these out
// as columns).
func FormatVariantReport(results []VariantResult) string {
	var b strings.Builder
	total, unpriced := 0.0, 0
	for _, r := range results {
		if r.Err == "" {
			total += r.CostUSD
			if r.Note != "" {
				unpriced++
			}
		}
	}
	fmt.Fprintf(&b, "**Model comparison** — %d models · total %s", len(results), formatUSD(total))
	if unpriced > 0 {
		fmt.Fprintf(&b, " (%d without pricing data)", unpriced)
	}
	b.WriteString(" · answers are not added to the conversation.\n\n")
	b.WriteString("| # | Model | Cost | Tokens | Time |\n|---|---|---|---|---|\n")
	for i, r := range results {
		fmt.Fprintf(&b, "| %d | `%s` | %s | %s | %s |\n", i+1, r.Model, variantCost(r), variantTokens(r), formatSeconds(r.DurationS))
	}
	for i, r := range results {
		fmt.Fprintf(&b, "\n#### Variant %d: %s\n\n", i+1, r.Model)
		fmt.Fprintf(&b, "_%s · %s · %s_\n\n", variantCost(r), variantTokens(r), formatSeconds(r.DurationS))
		if r.Err != "" {
			fmt.Fprintf(&b, "> Error: %s\n", strings.ReplaceAll(r.Err, "\n", " "))
			continue
		}
		answer := strings.TrimSpace(r.Response)
		if answer == "" {
			answer = "_(empty answer)_"
		}
		b.WriteString(answer + "\n")
	}
	return b.String()
}

func variantCost(r VariantResult) string {
	switch {
	case r.Err != "":
		return "error"
	case r.Note != "":
		return r.Note
	default:
		return formatUSD(r.CostUSD)
	}
}

func variantTokens(r VariantResult) string {
	if r.Err != "" {
		return "—"
	}
	return groupDigits(r.Tokens) + " tokens"
}

func formatUSD(v float64) string {
	if v > 0 && v < 0.01 {
		return fmt.Sprintf("$%.4f", v)
	}
	return fmt.Sprintf("$%.2f", v)
}

func formatSeconds(s float64) string { return strconv.FormatFloat(s, 'f', 1, 64) + " s" }

func groupDigits(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		return "-" + s
	}
	return s
}

// ── /diff ──────────────────────────────────────────────────────────────────

func (a *Agent) handleDiff(ctx context.Context, rest string) string {
	ws := a.commandWorkspace()
	var paths []string
	if rest != "" {
		// A path with spaces is taken whole when it exists; otherwise the
		// words are separate paths.
		candidate := rest
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(ws, candidate)
		}
		if _, err := os.Stat(candidate); err == nil {
			paths = []string{rest}
		} else {
			paths = strings.Fields(rest)
		}
	}
	res, err := tools.GitDiff(ctx, ws, tools.GitDiffOptions{
		Base:             "HEAD",
		Paths:            paths,
		IncludeUntracked: true,
		MaxBytes:         a.commandsConfig().DiffMaxBytes,
	})
	if err != nil {
		return "⚠️ /diff: " + err.Error()
	}
	return FormatDiffReport(res, paths, a.commandsConfig().DiffMaxBytes)
}

// DiffStats counts files, added and removed lines in a unified diff.
func DiffStats(text string) (files, added, removed int) {
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			files++
		case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
		case strings.HasPrefix(line, "+"):
			added++
		case strings.HasPrefix(line, "-"):
			removed++
		}
	}
	return files, added, removed
}

// FormatDiffReport renders a GitDiff result as Markdown with a ```diff
// fence (longer than any backtick run inside, so the diff cannot close it).
func FormatDiffReport(res *tools.GitDiffResult, paths []string, maxBytes int) string {
	var b strings.Builder
	scope := ""
	if len(paths) > 0 {
		scope = " · `" + strings.Join(paths, "`, `") + "`"
	}
	if strings.TrimSpace(res.Text) == "" {
		fmt.Fprintf(&b, "**Diff** · %s%s · no changes.", res.Compared, scope)
		return b.String()
	}
	files, added, removed := DiffStats(res.Text)
	fmt.Fprintf(&b, "**Diff** · %s%s · %d %s changed, +%d −%d\n\n", res.Compared, scope, files, plural(files, "file", "files"), added, removed)
	fence := "```"
	for strings.Contains(res.Text, fence) {
		fence += "`"
	}
	b.WriteString(fence + "diff\n")
	b.WriteString(strings.TrimRight(res.Text, "\n"))
	b.WriteString("\n" + fence + "\n")
	if res.Truncated {
		fmt.Fprintf(&b, "\n_Cut at %s bytes (commands.diff_max_bytes). Name a path, e.g. `/diff internal/agent`, to see the rest._\n", groupDigits(maxBytes))
	}
	if len(res.Skipped) > 0 {
		fmt.Fprintf(&b, "\n_Untracked files not shown: %s_\n", strings.Join(res.Skipped, ", "))
	}
	return b.String()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

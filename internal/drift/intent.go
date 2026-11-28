package drift

// Intent drift, part 3: the comparison.
//
// Two deterministic rules:
//
//   - forbidden_present: a forbid commitment names something the repository
//     has: a dependency, a file type, a new file, or (for a path) a changed
//     file under that path. "No SQLite" + modernc.org/sqlite in go.mod.
//   - outside_stack: an exclusive commitment ("Go + Postgres only") is in
//     force and something new appeared that the plan never names: a
//     dependency added since the baseline (or since HEAD), or a file type
//     that only new files have. "Postgres only" + a new dev.sqlite file.
//
// An exclusive commitment counts only when at least one of its terms is a
// technology this repository knows (a dependency word or a file type), so
// prose such as "desktop-only" does not restrict anything.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
)

// Divergence rules.
const (
	RuleForbiddenPresent = "forbidden_present"
	RuleOutsideStack     = "outside_stack"
)

// Evidence is one repository fact behind a divergence.
type Evidence struct {
	// Kind: dependency, file, file_type or changed_file.
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Line   int    `json:"line,omitempty"`
	Detail string `json:"detail"`
}

// Divergence is one place where the repository disagrees with the plan.
type Divergence struct {
	Rule        string     `json:"rule"`
	Term        string     `json:"term"`
	Commitment  Commitment `json:"commitment"`
	Evidence    []Evidence `json:"evidence"`
	Message     string     `json:"message"`
	Fingerprint string     `json:"fingerprint"`
	// New is true when this divergence has not been alerted before.
	New bool `json:"new"`
}

// IntentReport is the result of one intent-drift check.
type IntentReport struct {
	Workspace   string       `json:"workspace"`
	CheckedAt   time.Time    `json:"checked_at"`
	Sources     []Source     `json:"sources"`
	Commitments []Commitment `json:"commitments"`
	Divergences []Divergence `json:"divergences"`
	BaselineAt  time.Time    `json:"baseline_at,omitempty"`
	Files       int          `json:"files"`
	Deps        int          `json:"deps"`
	Git         bool         `json:"git"`
	Truncated   bool         `json:"truncated,omitempty"`
	// Note explains an empty result (no sources, no commitments).
	Note string `json:"note,omitempty"`
}

// IntentCheck is the input of CheckIntent.
type IntentCheck struct {
	Workspace string
	Sources   []Source
	// Store keeps the per-workspace baseline and which divergences were
	// already alerted. Nil compares against git HEAD only.
	Store *IntentStore
	// Rebaseline replaces the stored baseline with the current state.
	Rebaseline bool
	Inventory  InventoryOptions
	Now        func() time.Time
}

// maxEvidence is how many evidence items one divergence lists; the message
// says how many more there were.
const maxEvidence = 8

// CheckIntent compares the sources' commitments with the workspace.
func CheckIntent(ctx context.Context, c IntentCheck) (*IntentReport, error) {
	now := time.Now().UTC()
	if c.Now != nil {
		now = c.Now().UTC()
	}
	root, err := filepath.Abs(c.Workspace)
	if err != nil {
		return nil, err
	}
	report := &IntentReport{Workspace: root, CheckedAt: now, Sources: c.Sources, Divergences: []Divergence{}}
	report.Commitments = ExtractCommitments(c.Sources)
	if report.Commitments == nil {
		report.Commitments = []Commitment{}
	}
	inv, err := ScanRepository(ctx, root, c.Inventory)
	if err != nil {
		return nil, err
	}
	report.Files, report.Deps, report.Git, report.Truncated = inv.Files, len(inv.Deps), inv.Git, inv.Truncated

	var snap *intentSnapshot
	fresh := false
	if c.Store != nil {
		if snap, err = c.Store.load(root); err != nil {
			return nil, err
		}
		if snap == nil || c.Rebaseline {
			alerted := []string(nil)
			if snap != nil {
				alerted = snap.Alerted
			}
			snap = newSnapshot(root, inv, now)
			snap.Alerted = alerted
			snap.Accepted = c.Rebaseline
			fresh = true
			if err := c.Store.save(root, snap); err != nil {
				return nil, err
			}
		}
		report.BaselineAt = snap.CreatedAt
	}

	switch {
	case len(c.Sources) == 0:
		report.Note = "no plan, goal, standing orders or instruction files to compare against"
	case len(report.Commitments) == 0:
		report.Note = "the plan text states no technology or structure commitments (\"no X\", \"X only\", \"don't use X\")"
	}

	cmp := comparer{inv: inv, snap: snap, fresh: fresh}
	for _, cm := range report.Commitments {
		if cm.Kind == CommitForbid {
			report.Divergences = append(report.Divergences, cmp.forbidden(cm)...)
		}
	}
	report.Divergences = append(report.Divergences, cmp.outsideStack(report.Commitments, textWords(c.Sources))...)

	alerted := map[string]bool{}
	if snap != nil {
		for _, fp := range snap.Alerted {
			alerted[fp] = true
		}
	}
	for i := range report.Divergences {
		report.Divergences[i].New = !alerted[report.Divergences[i].Fingerprint]
	}
	return report, nil
}

type comparer struct {
	inv   *Inventory
	snap  *intentSnapshot
	fresh bool // the baseline was taken by this check
}

func depKey(d Dependency) string { return d.Manifest + ":" + d.Name }

// accepted: the user accepted a baseline (--rebaseline, "Accept current
// state as baseline"), so it alone decides what is new; uncommitted
// additions it already holds are no longer reported.
func (c comparer) accepted() bool { return c.snap != nil && c.snap.Accepted }

// newDep: added since the stored baseline, or not in the HEAD version of
// its manifest (unless an accepted baseline already holds it).
func (c comparer) newDep(d Dependency) bool {
	if c.accepted() {
		return !c.snap.hasDep(depKey(d))
	}
	if c.snap != nil && !c.fresh && !c.snap.hasDep(depKey(d)) {
		return true
	}
	return c.inv.HeadDeps != nil && !c.inv.HeadDeps[depKey(d)]
}

func (c comparer) forbidden(cm Commitment) []Divergence {
	var out []Divergence
	for _, term := range cm.Terms {
		var ev []Evidence
		switch {
		case isPathTerm(term):
			for _, f := range c.inv.Changed {
				if pathUnder(f, term) {
					ev = append(ev, Evidence{Kind: "changed_file", Path: f, Detail: f + " is changed in the working tree"})
				}
			}
		case isExtTerm(term):
			ext := strings.TrimPrefix(strings.TrimPrefix(term, "*"), ".")
			if example, ok := c.inv.Exts[ext]; ok {
				ev = append(ev, Evidence{Kind: "file_type", Path: example, Detail: "." + ext + " files exist, e.g. " + example})
			}
		default:
			for _, d := range c.inv.Deps {
				// An indirect requirement was pulled in by another
				// dependency, not chosen; the direct one it came with is
				// what a plan talks about.
				if !d.Indirect && depMatches(term, d.Name) {
					ev = append(ev, Evidence{Kind: "dependency", Path: d.Manifest, Line: d.Line, Detail: fmt.Sprintf("dependency %s (%s:%d)", d.Name, d.Manifest, d.Line)})
				}
			}
			for ext, example := range c.inv.Exts {
				if matchWord(term, ext) {
					ev = append(ev, Evidence{Kind: "file_type", Path: example, Detail: "." + ext + " files exist, e.g. " + example})
				}
			}
			for _, f := range c.inv.NewFiles {
				for _, w := range fileWords(f) {
					if matchWord(term, w) {
						ev = append(ev, Evidence{Kind: "file", Path: f, Detail: "new file " + f})
						break
					}
				}
			}
		}
		if len(ev) == 0 {
			continue
		}
		sortEvidence(ev)
		out = append(out, finish(Divergence{
			Rule: RuleForbiddenPresent, Term: term, Commitment: cm, Evidence: ev,
			Message: fmt.Sprintf("%s says %q, but the repository has %s", where(cm), cm.Text, evidenceSummary(ev)),
		}))
	}
	return out
}

func (c comparer) outsideStack(commitments []Commitment, words map[string]bool) []Divergence {
	var stack *Commitment
	for i := range commitments {
		if commitments[i].Kind == CommitExclusive && c.knowsAny(commitments[i].Terms) {
			stack = &commitments[i]
			break
		}
	}
	if stack == nil {
		return nil
	}
	mentioned := func(tokens ...string) bool {
		for _, t := range tokens {
			if words[t] || words[stripDigits(t)] {
				return true
			}
			if len(t) >= minPrefixMatch {
				for w := range words {
					if matchWord(t, w) {
						return true
					}
				}
			}
		}
		return false
	}
	var out []Divergence
	for _, d := range c.inv.Deps {
		if d.Indirect || !c.newDep(d) {
			continue
		}
		var toks []string
		for _, t := range depTokens(d.Name) {
			if len(t) >= minDistinctToken || t == depIdentity(d.Name) {
				toks = append(toks, t)
			}
		}
		if mentioned(toks...) {
			continue
		}
		ev := []Evidence{{Kind: "dependency", Path: d.Manifest, Line: d.Line, Detail: fmt.Sprintf("new dependency %s (%s:%d)", d.Name, d.Manifest, d.Line)}}
		out = append(out, finish(Divergence{
			Rule: RuleOutsideStack, Term: d.Name, Commitment: *stack, Evidence: ev,
			Message: fmt.Sprintf("%s limits the stack (%q), but %s is not named anywhere in the plan", where(*stack), stack.Text, ev[0].Detail),
		}))
	}
	for _, ext := range c.newExts() {
		if mentioned(ext) {
			continue
		}
		var ev []Evidence
		for _, f := range c.inv.NewFiles {
			if fileExt(f) == ext {
				ev = append(ev, Evidence{Kind: "file", Path: f, Detail: "new file " + f})
			}
		}
		if len(ev) == 0 {
			ev = append(ev, Evidence{Kind: "file_type", Path: c.inv.Exts[ext], Detail: "." + ext + " files appeared since the baseline, e.g. " + c.inv.Exts[ext]})
		}
		sortEvidence(ev)
		out = append(out, finish(Divergence{
			Rule: RuleOutsideStack, Term: "." + ext, Commitment: *stack, Evidence: ev,
			Message: fmt.Sprintf("%s limits the stack (%q), but a new file type .%s is not named anywhere in the plan: %s", where(*stack), stack.Text, ext, evidenceSummary(ev)),
		}))
	}
	return out
}

// knowsAny: one of the terms is a dependency word or a file type here.
func (c comparer) knowsAny(terms []string) bool {
	for _, t := range terms {
		for ext := range c.inv.Exts {
			if matchWord(t, ext) {
				return true
			}
		}
		for _, d := range c.inv.Deps {
			if depMatches(t, d.Name) {
				return true
			}
		}
	}
	return false
}

// newExts: file types that only new files have, or that the stored
// baseline did not have.
func (c comparer) newExts() []string {
	newCount, allNew := map[string]int{}, map[string]bool{}
	for _, f := range c.inv.NewFiles {
		if ext := fileExt(f); ext != "" {
			newCount[ext]++
		}
	}
	for ext := range c.inv.Exts {
		if c.accepted() {
			if !c.snap.hasExt(ext) {
				allNew[ext] = true
			}
			continue
		}
		if c.snap != nil && !c.fresh && !c.snap.hasExt(ext) {
			allNew[ext] = true
		}
		if n := newCount[ext]; n > 0 && n == c.inv.extCount[ext] {
			allNew[ext] = true
		}
	}
	out := make([]string, 0, len(allNew))
	for ext := range allNew {
		out = append(out, ext)
	}
	sort.Strings(out)
	return out
}

func where(cm Commitment) string {
	if cm.Line > 0 {
		return fmt.Sprintf("%s:%d", cm.Source, cm.Line)
	}
	return cm.Source
}

func sortEvidence(ev []Evidence) {
	sort.SliceStable(ev, func(i, j int) bool {
		if ev[i].Path != ev[j].Path {
			return ev[i].Path < ev[j].Path
		}
		return ev[i].Line < ev[j].Line
	})
}

func evidenceSummary(ev []Evidence) string {
	parts := make([]string, 0, maxEvidence)
	for i, e := range ev {
		if i == maxEvidence {
			break
		}
		parts = append(parts, e.Detail)
	}
	s := strings.Join(parts, "; ")
	if len(ev) > maxEvidence {
		s += fmt.Sprintf("; and %d more", len(ev)-maxEvidence)
	}
	return s
}

func finish(d Divergence) Divergence {
	if len(d.Evidence) > maxEvidence {
		d.Evidence = d.Evidence[:maxEvidence]
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s:%d\x00", d.Rule, d.Term, d.Commitment.Source, d.Commitment.Line)
	for _, e := range d.Evidence {
		fmt.Fprintf(h, "%s\x00%s\x00", e.Kind, e.Path)
	}
	d.Fingerprint = hex.EncodeToString(h.Sum(nil))[:16]
	return d
}

// FormatIntentReport renders a short multi-line summary.
func FormatIntentReport(r *IntentReport) string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Intent drift for %s: %d commitment(s) from %d source(s), %d divergence(s)\n", r.Workspace, len(r.Commitments), len(r.Sources), len(r.Divergences))
	if r.Note != "" {
		fmt.Fprintf(&b, "  %s\n", r.Note)
	}
	for _, d := range r.Divergences {
		fmt.Fprintf(&b, "  - %s\n", d.Message)
	}
	return b.String()
}

// ── baseline store ────────────────────────────────────────────────────

// IntentStore keeps one baseline per workspace under dir
// (<home>/drift/intent).
type IntentStore struct {
	dir string
	mu  sync.Mutex
}

// NewIntentStore returns a store rooted at dir.
func NewIntentStore(dir string) *IntentStore { return &IntentStore{dir: dir} }

type intentSnapshot struct {
	Workspace string    `json:"workspace"`
	CreatedAt time.Time `json:"created_at"`
	Deps      []string  `json:"deps"`
	Exts      []string  `json:"exts"`
	Alerted   []string  `json:"alerted,omitempty"`
	// Accepted: taken on request (rebaseline), not by the first check.
	Accepted bool `json:"accepted,omitempty"`
}

func newSnapshot(root string, inv *Inventory, now time.Time) *intentSnapshot {
	s := &intentSnapshot{Workspace: root, CreatedAt: now}
	for _, d := range inv.Deps {
		s.Deps = append(s.Deps, depKey(d))
	}
	for ext := range inv.Exts {
		s.Exts = append(s.Exts, ext)
	}
	sort.Strings(s.Deps)
	sort.Strings(s.Exts)
	return s
}

func (s *intentSnapshot) hasDep(key string) bool {
	i := sort.SearchStrings(s.Deps, key)
	return i < len(s.Deps) && s.Deps[i] == key
}

func (s *intentSnapshot) hasExt(ext string) bool {
	i := sort.SearchStrings(s.Exts, ext)
	return i < len(s.Exts) && s.Exts[i] == ext
}

func (st *IntentStore) path(root string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(root))))
	return filepath.Join(st.dir, hex.EncodeToString(sum[:])[:16]+".json")
}

func (st *IntentStore) load(root string) (*intentSnapshot, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	data, err := os.ReadFile(st.path(root))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("drift: read intent baseline: %w", err)
	}
	var s intentSnapshot
	if err := json.Unmarshal(data, &s); err != nil {
		// A corrupt baseline is replaced by a fresh one rather than
		// blocking every check.
		return nil, nil
	}
	sort.Strings(s.Deps)
	sort.Strings(s.Exts)
	return &s, nil
}

func (st *IntentStore) save(root string, s *intentSnapshot) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := os.MkdirAll(st.dir, 0o750); err != nil {
		return fmt.Errorf("drift: mkdir: %w", err)
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(st.path(root), data, 0o600)
}

// MarkAlerted records that these divergences were alerted, so later checks
// report them with New=false.
func (st *IntentStore) MarkAlerted(workspace string, fingerprints []string) error {
	if len(fingerprints) == 0 {
		return nil
	}
	root, err := filepath.Abs(workspace)
	if err != nil {
		return err
	}
	snap, err := st.load(root)
	if err != nil {
		return err
	}
	if snap == nil {
		snap = &intentSnapshot{Workspace: root, CreatedAt: time.Now().UTC()}
	}
	seen := map[string]bool{}
	for _, fp := range snap.Alerted {
		seen[fp] = true
	}
	for _, fp := range fingerprints {
		if !seen[fp] {
			seen[fp] = true
			snap.Alerted = append(snap.Alerted, fp)
		}
	}
	return st.save(root, snap)
}

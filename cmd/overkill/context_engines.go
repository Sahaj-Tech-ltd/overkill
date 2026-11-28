package main

// Context engines (docs/context-engines.md): prompt compression, reflexion
// notes, the harness-event digest, standing orders and knowledge
// introspection. wireContextEngines is called for every agent this binary
// builds: the shared session configurator (overkill run, TUI, serve,
// desktop-server) and every gateway (daemon, discord, telegram,
// slack, matrix, mattermost, signal, bridge, web).

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
	"github.com/Sahaj-Tech-ltd/overkill/internal/compaction"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/introspection"
	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// contextEngineEnv is what wireContextEngines needs from a runtime.
type contextEngineEnv struct {
	cfg       *config.Config
	home      string
	workspace string
	// orders is the shared standing-orders store; nil opens
	// <home>/standing-orders.jsonl.
	orders *automation.OrdersFile
}

// sharedOrders unwraps the runtime's standing-orders store when it is the
// file store (nil otherwise, so wireContextEngines opens the home's file).
func sharedOrders(store tools.StandingOrdersStore) *automation.OrdersFile {
	o, _ := store.(*automation.OrdersFile)
	return o
}

// sessionContextConfigurator chains the context engines after an existing
// api.SessionRuntime.ConfigureAgent hook.
func sessionContextConfigurator(base func(*agent.Agent, providers.Provider), env contextEngineEnv) func(*agent.Agent, providers.Provider) {
	return func(a *agent.Agent, prov providers.Provider) {
		if base != nil {
			base(a, prov)
		}
		wireContextEngines(a, prov, env)
	}
}

// wireGatewayContextEngines is the gateway entry point: gateways build their
// agent directly and run in the process working directory.
func wireGatewayContextEngines(a *agent.Agent, prov providers.Provider, cfg *config.Config, home, workspace string) {
	wireContextEngines(a, prov, contextEngineEnv{cfg: cfg, home: home, workspace: workspace})
}

// wireContextEngines installs every context engine the config enables and
// the slash commands that manage them (/orders, /introspect, /harness),
// which are registered regardless so the user can always inspect state.
func wireContextEngines(a *agent.Agent, prov providers.Provider, env contextEngineEnv) {
	if a == nil {
		return
	}
	cfg := env.cfg
	if cfg == nil {
		cfg = config.Default()
	}
	if env.orders == nil && env.home != "" {
		if o, err := automation.NewOrdersFile(filepath.Join(env.home, "standing-orders.jsonl")); err == nil {
			env.orders = o
		} else {
			log.Printf("context engines: standing orders: %v", err)
		}
	}
	wirePromptCompression(a, prov, cfg)
	wireReflexion(a, cfg)
	wireHarnessDigest(a, cfg, env.home)
	wireStandingOrders(a, cfg, env.orders)
	wireIntrospection(a, prov, cfg, env.home, env.workspace)
}

// ── Prompt compression (compaction.prompt_compress) ───────────────────

func wirePromptCompression(a *agent.Agent, prov providers.Provider, cfg *config.Config) {
	c := cfg.Compaction
	if !c.PromptCompress || prov == nil {
		a.SetPromptCompressor(nil, 0)
		return
	}
	model := firstNonEmpty(c.PromptCompressModel, c.Model, pickCheapestModel(prov), a.Model())
	comp := compaction.NewAgentPromptCompressor(prov, model)
	inner := comp.Inner()
	if c.PromptCompressMinSaving > 0 {
		inner.SetMinSavingRatio(c.PromptCompressMinSaving)
	}
	inner.SetMinTokens(c.PromptCompressMinTokens)
	inner.SetMaxTokens(c.PromptCompressMaxTokens)
	trigger := c.PromptCompressTrigger
	if trigger <= 0 || trigger > 1 {
		trigger = config.DefaultPromptCompressTrigger
	}
	a.SetPromptCompressor(comp, trigger)
	timeout := c.PromptCompressTimeoutSec
	if timeout <= 0 {
		timeout = config.DefaultPromptCompressTimeoutSec
	}
	a.SetPromptCompressTimeout(time.Duration(timeout) * time.Second)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ── Reflexion notes (reflexion.enabled) ────────────────────────────────

// defaultReflexionNotes is the per-batch cap when reflexion.max_notes_per_turn
// is unset.
const defaultReflexionNotes = 2

func wireReflexion(a *agent.Agent, cfg *config.Config) {
	if !cfg.Reflexion.Enabled {
		a.SetReflector(nil)
		a.SetReflectionBudget(0)
		return
	}
	a.SetReflector(newReflectorAdapter(nil))
	n := cfg.Reflexion.MaxNotesPerTurn
	if n <= 0 {
		n = defaultReflexionNotes
	}
	a.SetReflectionBudget(n)
}

// ── Harness-event digest (harness_digest.enabled) ──────────────────────

func wireHarnessDigest(a *agent.Agent, cfg *config.Config, home string) {
	h := cfg.HarnessDigest
	if h.Enabled {
		d := agent.NewHarnessDigest(agent.HarnessDigestConfig{
			MaxItems:     h.MaxItems,
			MaxChars:     h.MaxChars,
			Kinds:        h.Kinds,
			DedupeWindow: time.Duration(h.DedupeWindowSec) * time.Second,
		})
		if h.JournalAlerts && home != "" {
			d.AddSource(newJournalAlertSource(filepath.Join(home, "alerts"), a.SessionID, time.Now()).poll)
		}
		a.SetHarnessDigest(d)
	} else {
		a.SetHarnessDigest(nil)
	}
	// The reply describes this agent as it was wired; a later config.update
	// applies to new chats only.
	journalAlerts := h.JournalAlerts && home != ""
	a.RegisterSlashCommand(agent.SlashInfo{Name: "harness", Usage: "/harness", Description: "Show the harness notes the agent will see next turn"}, func(context.Context, string) string {
		return harnessSlashReply(a, journalAlerts)
	})
}

func harnessSlashReply(a *agent.Agent, journalAlerts bool) string {
	d := a.HarnessDigest()
	if d == nil {
		return "Harness notes are off (harness_digest.enabled = false). Turn them on in Settings → Agent behaviour."
	}
	pending := d.Pending()
	var b strings.Builder
	b.WriteString("**Harness notes** are on: red-team recommendations, compaction, truth-source flags, diagnostic suggestions, recovery analyses, failed verifications")
	if journalAlerts {
		b.WriteString(" and journal alerts")
	}
	b.WriteString(" reach the model at its next request.\n")
	if len(pending) == 0 {
		b.WriteString("Nothing is waiting right now.")
		return b.String()
	}
	fmt.Fprintf(&b, "Waiting for the next request (%d):\n", len(pending))
	for _, it := range pending {
		fmt.Fprintf(&b, "- [%s] %s\n", it.Kind, it.Text)
	}
	return strings.TrimRight(b.String(), "\n")
}

// journalAlertSource feeds pending journal alerts raised during this
// session (or daemon-wide) into the digest, once each.
type journalAlertSource struct {
	dir     string
	session func() string
	since   time.Time

	mu    sync.Mutex
	stamp time.Time
	size  int64
	seen  map[string]bool
}

func newJournalAlertSource(dir string, session func() string, since time.Time) *journalAlertSource {
	return &journalAlertSource{dir: dir, session: session, since: since, seen: map[string]bool{}}
}

func (s *journalAlertSource) poll() []agent.DigestItem {
	path := filepath.Join(s.dir, "alerts.json")
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if info.ModTime().Equal(s.stamp) && info.Size() == s.size {
		return nil
	}
	s.stamp, s.size = info.ModTime(), info.Size()
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return nil
	}
	var alerts []journal.Alert
	if err := json.Unmarshal(data, &alerts); err != nil {
		return nil
	}
	sid := ""
	if s.session != nil {
		sid = s.session()
	}
	var out []agent.DigestItem
	for _, al := range alerts {
		if al.Acknowledged || s.seen[al.ID] || al.Timestamp.Before(s.since) {
			continue
		}
		if al.SessionID != "" && al.SessionID != sid {
			continue
		}
		s.seen[al.ID] = true
		out = append(out, agent.DigestItem{Kind: "journal_alert", Text: fmt.Sprintf("Journal alert (%s): %s", al.Type, al.Message), Key: "journal_alert\x00" + al.ID, At: al.Timestamp})
	}
	return out
}

// ── Standing orders (standing_orders.inject) ───────────────────────────

// defaultOrdersMaxChars caps the injected block when
// standing_orders.max_chars is unset.
const defaultOrdersMaxChars = 4000

func wireStandingOrders(a *agent.Agent, cfg *config.Config, orders *automation.OrdersFile) {
	if orders == nil {
		a.RemovePromptSection("standing_orders")
		return
	}
	inject := cfg.StandingOrders.Inject
	if inject {
		max := cfg.StandingOrders.MaxChars
		if max <= 0 {
			max = defaultOrdersMaxChars
		}
		a.AddPromptSection(agent.PromptSection{
			Name:     "standing_orders",
			Verbatim: true,
			MaxChars: max,
			Render: func(context.Context, string) string {
				return orders.PromptSnippet()
			},
		})
	} else {
		a.RemovePromptSection("standing_orders")
	}
	a.RegisterSlashCommand(agent.SlashInfo{Name: "orders", Usage: "/orders [add <text> | on <n> | off <n> | rm <n>]", Description: "List or change the standing orders every prompt carries"}, func(_ context.Context, args string) string {
		return ordersSlashReply(orders, inject, args)
	})
}

func ordersSlashReply(orders *automation.OrdersFile, inject bool, args string) string {
	verb, rest := splitVerb(args)
	switch verb {
	case "", "list", "ls":
	case "add":
		if strings.TrimSpace(rest) == "" {
			return "Usage: /orders add <text>"
		}
		so, err := orders.Add(rest)
		if err != nil {
			return "Could not add the standing order: " + err.Error()
		}
		return fmt.Sprintf("Added standing order: %s\n\n%s", so.Text, ordersList(orders, inject))
	case "on", "off", "enable", "disable":
		so, err := resolveOrder(orders, rest)
		if err != nil {
			return err.Error()
		}
		on := verb == "on" || verb == "enable"
		if err := orders.SetEnabled(so.ID, on); err != nil {
			return "Could not change the standing order: " + err.Error()
		}
		return ordersList(orders, inject)
	case "rm", "remove", "delete":
		so, err := resolveOrder(orders, rest)
		if err != nil {
			return err.Error()
		}
		if err := orders.Remove(so.ID); err != nil {
			return "Could not remove the standing order: " + err.Error()
		}
		return fmt.Sprintf("Removed: %s\n\n%s", so.Text, ordersList(orders, inject))
	default:
		return "Usage: /orders [add <text> | on <n> | off <n> | rm <n>]"
	}
	return ordersList(orders, inject)
}

func ordersList(orders *automation.OrdersFile, inject bool) string {
	all := orders.All()
	var b strings.Builder
	if inject {
		b.WriteString("**Standing orders** (enabled ones are in every system prompt):\n")
	} else {
		b.WriteString("**Standing orders** (not injected: standing_orders.inject is off; turn it on in Settings → Agent behaviour):\n")
	}
	if len(all) == 0 {
		b.WriteString("None yet. Add one with /orders add <text>.")
		return b.String()
	}
	for i, so := range all {
		mark := "on "
		if !so.Enabled {
			mark = "off"
		}
		fmt.Fprintf(&b, "%d. [%s] %s\n", i+1, mark, so.Text)
	}
	b.WriteString("Change with /orders on|off|rm <n>.")
	return b.String()
}

func resolveOrder(orders *automation.OrdersFile, ref string) (automation.StandingOrder, error) {
	ref = strings.TrimSpace(ref)
	all := orders.All()
	if ref == "" {
		return automation.StandingOrder{}, fmt.Errorf("Name the order by its number from /orders")
	}
	if n, err := strconv.Atoi(ref); err == nil {
		if n < 1 || n > len(all) {
			return automation.StandingOrder{}, fmt.Errorf("There is no standing order %d (there are %d)", n, len(all))
		}
		return all[n-1], nil
	}
	for _, so := range all {
		if so.ID == ref || strings.HasPrefix(so.ID, ref) {
			return so, nil
		}
	}
	return automation.StandingOrder{}, fmt.Errorf("No standing order matches %q", ref)
}

func splitVerb(args string) (string, string) {
	args = strings.TrimSpace(args)
	if args == "" {
		return "", ""
	}
	fields := strings.Fields(args)
	verb := strings.ToLower(fields[0])
	return verb, strings.TrimSpace(strings.TrimPrefix(args, fields[0]))
}

// ── Knowledge introspection (introspection.inject) ─────────────────────

// defaultIntrospectionPromptChars caps the prompt section when
// introspection.prompt_max_chars is unset.
const defaultIntrospectionPromptChars = 1500

// defaultIntrospectionTimeoutSec bounds one generation run when
// introspection.timeout_sec is unset.
const defaultIntrospectionTimeoutSec = 300

func wireIntrospection(a *agent.Agent, prov providers.Provider, cfg *config.Config, home, workspace string) {
	if home == "" {
		return
	}
	dir := introspection.WorkspaceDir(home, workspace)
	// The prompt section and /introspect point the model at
	// overkill_introspect; gateway registries do not include it, so make sure
	// this agent has it, reading the same per-workspace folder.
	a.EnsureTool(tools.NewIntrospectTool(dir))
	inject := cfg.Introspection.Inject
	icfg := cfg.Introspection
	if inject {
		max := cfg.Introspection.PromptMaxChars
		if max <= 0 {
			max = defaultIntrospectionPromptChars
		}
		a.AddPromptSection(agent.PromptSection{
			Name:     "introspection",
			MaxChars: max,
			Render: func(context.Context, string) string {
				return introspectionPromptSection(dir, max)
			},
		})
	} else {
		a.RemovePromptSection("introspection")
	}
	a.RegisterSlashCommand(agent.SlashInfo{Name: "introspect", Usage: "/introspect [regenerate [codebase|architecture|issues|model|all]]", Description: "Show or regenerate the knowledge notes about this workspace"}, func(_ context.Context, args string) string {
		verb, rest := splitVerb(args)
		switch verb {
		case "", "status":
			return introspectionStatusReply(dir, workspace, inject)
		case "regenerate", "regen", "generate", "refresh":
			types, err := introspectionTypes(rest)
			if err != nil {
				return err.Error()
			}
			msg, _ := startIntrospection(introspectionRequest{
				dir: dir, workspace: workspace, provider: prov, model: a.Model(), cfg: icfg, types: types,
				done: func(summary string) { a.AddHarnessNote("introspection", summary) },
			})
			return msg
		default:
			return "Usage: /introspect [regenerate [codebase|architecture|issues|model|all]]"
		}
	})
}

// introspectionPromptSection lists the notes that exist and includes the
// head of CODEBASE.md, pointing the agent at overkill_introspect.
func introspectionPromptSection(dir string, max int) string {
	status := introspection.Status(dir)
	var have []string
	for _, st := range status {
		if st.Exists {
			have = append(have, fmt.Sprintf("%s (updated %s)", st.Topic, st.UpdatedAt.Format("2006-01-02")))
		}
	}
	if len(have) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("INTROSPECTION NOTES about this workspace: ")
	b.WriteString(strings.Join(have, ", "))
	b.WriteString(". Read one with the overkill_introspect tool (topic: codebase, architecture, issues or model) before large changes; they may be stale, the code wins.")
	if data, err := os.ReadFile(filepath.Join(dir, string(introspection.FileCodebase))); err == nil {
		head := strings.TrimSpace(stripHTMLComments(string(data)))
		budget := max - b.Len() - 40
		if budget > 200 && head != "" {
			if r := []rune(head); len(r) > budget {
				head = string(r[:budget]) + "…"
			}
			b.WriteString("\nCODEBASE.md (head):\n")
			b.WriteString(head)
		}
	}
	return b.String()
}

func stripHTMLComments(s string) string {
	for {
		i := strings.Index(s, "<!--")
		if i < 0 {
			return s
		}
		j := strings.Index(s[i:], "-->")
		if j < 0 {
			return s[:i]
		}
		s = s[:i] + s[i+j+3:]
	}
}

func introspectionTypes(arg string) ([]introspection.FileType, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" || strings.EqualFold(arg, "all") {
		return introspection.AllFileTypes, nil
	}
	var out []introspection.FileType
	for _, name := range strings.FieldsFunc(arg, func(r rune) bool { return r == ',' || r == ' ' }) {
		ft, ok := introspection.TopicFor(name)
		if !ok {
			return nil, fmt.Errorf("Unknown note %q. Choose codebase, architecture, issues, model or all.", name)
		}
		out = append(out, ft)
	}
	return out, nil
}

func introspectionStatusReply(dir, workspace string, inject bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Introspection notes** for %s (%s):\n", orWorkspace(workspace), dir)
	for _, st := range introspection.Status(dir) {
		if st.Exists {
			fmt.Fprintf(&b, "- %s: %s, updated %s\n", st.Topic, humanizeSize(st.Bytes), st.UpdatedAt.Format("2006-01-02 15:04"))
		} else {
			fmt.Fprintf(&b, "- %s: not generated\n", st.Topic)
		}
	}
	if job := introspectionJobFor(dir); job != "" {
		b.WriteString(job + "\n")
	}
	if inject {
		b.WriteString("The agent sees which notes exist each turn and reads them with overkill_introspect.")
	} else {
		b.WriteString("Not in the prompt (introspection.inject is off); the agent can still read them with overkill_introspect.")
	}
	b.WriteString(" Regenerate with /introspect regenerate.")
	return b.String()
}

func orWorkspace(ws string) string {
	if ws == "" {
		return "this workspace"
	}
	return ws
}

// introspectionRequest is one regeneration run.
type introspectionRequest struct {
	dir       string
	workspace string
	provider  providers.Provider
	model     string
	cfg       config.IntrospectionConfig
	types     []introspection.FileType
	done      func(summary string)
}

var (
	introspectionMu   sync.Mutex
	introspectionJobs = map[string]string{} // dir → progress line while running
)

func introspectionJobFor(dir string) string {
	introspectionMu.Lock()
	defer introspectionMu.Unlock()
	return introspectionJobs[dir]
}

// startIntrospection regenerates notes in the background so the turn (and
// the user) never waits on several model calls. One run per workspace.
func startIntrospection(req introspectionRequest) (string, bool) {
	if req.workspace == "" {
		return "There is no workspace folder for this session, so there is no repository to describe.", false
	}
	introspectionMu.Lock()
	if running := introspectionJobs[req.dir]; running != "" {
		introspectionMu.Unlock()
		return "Already regenerating: " + running, false
	}
	introspectionJobs[req.dir] = "regeneration started " + time.Now().Format("15:04:05")
	introspectionMu.Unlock()
	names := make([]string, 0, len(req.types))
	for _, ft := range req.types {
		names = append(names, introspection.TopicName(ft))
	}
	go func() {
		summary := runIntrospection(req)
		introspectionMu.Lock()
		delete(introspectionJobs, req.dir)
		introspectionMu.Unlock()
		if req.done != nil {
			req.done(summary)
		}
	}()
	return fmt.Sprintf("Regenerating %s from %s in the background. /introspect shows progress; the agent is told when the notes are ready.", strings.Join(names, ", "), req.workspace), true
}

// runIntrospection generates the requested notes and returns a summary.
func runIntrospection(req introspectionRequest) string {
	timeout := req.cfg.TimeoutSec
	if timeout <= 0 {
		timeout = defaultIntrospectionTimeoutSec
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()
	model := firstNonEmpty(req.cfg.Model)
	providerName := ""
	if req.provider != nil {
		providerName = req.provider.Name()
		if model == "" {
			model = firstNonEmpty(pickCheapestModel(req.provider), req.model)
		}
	}
	intro := introspection.NewIntrospector(req.dir, req.provider, model)
	intro.SetRepo(req.workspace, introspection.GatherOptions{MaxFiles: req.cfg.MaxFiles, MaxInputChars: req.cfg.MaxInputChars, MaxTodoMatches: req.cfg.MaxTodoMatches})
	intro.SetProviderName(providerName)
	intro.SetModelInUse(req.model)
	var done, failed []string
	for i, ft := range req.types {
		introspectionMu.Lock()
		introspectionJobs[req.dir] = fmt.Sprintf("regenerating %s (%d of %d)", introspection.TopicName(ft), i+1, len(req.types))
		introspectionMu.Unlock()
		if _, err := intro.Generate(ctx, ft); err != nil {
			failed = append(failed, fmt.Sprintf("%s (%v)", introspection.TopicName(ft), err))
			continue
		}
		done = append(done, introspection.TopicName(ft))
	}
	summary := "Introspection notes regenerated"
	if len(done) > 0 {
		summary += ": " + strings.Join(done, ", ")
	}
	if len(failed) > 0 {
		summary += "; failed: " + strings.Join(failed, "; ")
	}
	return summary + ". Read them with overkill_introspect."
}

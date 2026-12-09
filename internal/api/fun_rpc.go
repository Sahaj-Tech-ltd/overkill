package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/drift"
	"github.com/Sahaj-Tech-ltd/overkill/internal/features"
	"github.com/Sahaj-Tech-ltd/overkill/internal/hooks"
	"github.com/Sahaj-Tech-ltd/overkill/internal/personality"
)

// ── Host wiring report ────────────────────────────────────────────────

// HostFeature is what the host process (cmd/overkill) reports about an
// exclusive it wires outside this package. State is "on", "off",
// "unwired" or "unavailable"; for a feature that also has a live switch in
// this server (a feature flag), "on" means wired and the switch decides.
type HostFeature struct {
	State  string
	Reason string
}

// ExclusivesHost describes the host's wiring for exclusives.status and the
// personality runtime.
type ExclusivesHost struct {
	// Home is the Overkill home where personality state persists
	// (memories/relationship-arc.json, memories/relationship.json,
	// drift/baseline.json, memories/model_fingerprint.json). Empty keeps
	// everything in memory and skips cold start and drift.
	Home string
	// Features maps exclusive IDs to what the host wired.
	Features map[string]HostFeature
}

// ConfigureExclusives records the host's wiring. Call before Start.
func (s *Server) ConfigureExclusives(host ExclusivesHost) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fun.mu.Lock()
	s.fun.host = &host
	rt := s.fun.rt
	s.fun.mu.Unlock()
	if rt != nil {
		rt.setHome(host.Home)
	}
}

// funState is the Server's personality/exclusives runtime holder.
type funState struct {
	mu   sync.Mutex
	rt   *funRuntime
	host *ExclusivesHost
}

// funRT returns the server's personality runtime, creating it on first use.
// The caller must hold s.mu (read or write): creation reads s.cfg.
func (s *Server) funRT() *funRuntime {
	s.fun.mu.Lock()
	defer s.fun.mu.Unlock()
	if s.fun.rt == nil {
		level := personality.LevelOff
		if s.cfg != nil {
			level = personality.ParseLevel(s.cfg.Personality.Level)
		}
		s.fun.rt = newFunRuntime(level)
		if s.fun.host != nil {
			s.fun.rt.setHome(s.fun.host.Home)
		}
	}
	return s.fun.rt
}

// funRTIfReady returns the runtime without creating it (no lock needed).
func (s *Server) funRTIfReady() *funRuntime {
	s.fun.mu.Lock()
	defer s.fun.mu.Unlock()
	return s.fun.rt
}

// hostFeature returns the host's report for id. The caller holds s.mu.
func (s *Server) hostFeature(id string) (HostFeature, bool) {
	s.fun.mu.Lock()
	defer s.fun.mu.Unlock()
	if s.fun.host == nil {
		return HostFeature{}, false
	}
	f, ok := s.fun.host.Features[id]
	return f, ok
}

// ── Personality runtime ───────────────────────────────────────────────

// funRuntime holds the process-wide personality subsystems shared by every
// session agent of this server: one user, one relationship.
type funRuntime struct {
	level    atomic.Int32
	observed atomic.Int64 // user messages fed to the style inferencer

	facts       *personality.FunFactDB
	quotes      *personality.MovieQuotes
	cooking     *personality.CookingMode
	beats       *personality.RelationshipTracker
	style       *personality.StyleInferencer
	blindSpot   *personality.BlindSpotDetector
	frustration *personality.FrustrationDetector
	clock       func() time.Time

	mu          sync.Mutex
	home        string
	coldStart   *personality.ColdStartManager
	profile     *personality.ColdStartProfile
	turns       map[string]*funTurn
	lastDrift   string
	driftChecks int

	// intent is the plan-versus-codebase drift check (intent_drift.go).
	intent intentState
}

// funTurn is the per-session directive set for the turn in progress.
type funTurn struct {
	input      string
	at         time.Time
	directives []string
}

func newFunRuntime(level personality.Level) *funRuntime {
	rt := &funRuntime{
		facts:       personality.NewFunFactDB(),
		quotes:      personality.NewMovieQuotes(),
		cooking:     personality.NewCookingMode(),
		beats:       personality.NewRelationshipTracker(),
		style:       personality.NewStyleInferencer(),
		blindSpot:   personality.NewBlindSpotDetector(),
		frustration: personality.NewFrustrationDetector(nil, ""),
		clock:       time.Now,
		turns:       make(map[string]*funTurn),
	}
	rt.level.Store(int32(level))
	return rt
}

// inferredStyle is the short-term style once at least one message has
// been observed (before that the inferencer only holds its defaults).
func (rt *funRuntime) inferredStyle() *personality.WorkingStyle {
	if rt.observed.Load() == 0 {
		return nil
	}
	return rt.style.Current()
}

func (rt *funRuntime) Level() personality.Level { return personality.Level(rt.level.Load()) }

func (rt *funRuntime) setLevel(l personality.Level) { rt.level.Store(int32(l)) }

func (rt *funRuntime) arcPath() string {
	if rt.home == "" {
		return ""
	}
	return filepath.Join(rt.home, "memories", "relationship-arc.json")
}

// setHome switches persistence on: loads saved milestones and the
// cold-start profile.
func (rt *funRuntime) setHome(home string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if home == rt.home {
		return
	}
	rt.home = home
	rt.coldStart, rt.profile = nil, nil
	if home == "" {
		return
	}
	if err := rt.beats.LoadFromFile(rt.arcPath()); err != nil {
		log.Printf("personality: relationship arc: %v", err)
	}
	rt.coldStart = personality.NewColdStartManager(filepath.Join(home, "memories"))
	if profile, err := rt.coldStart.LoadExistingProfile(); err == nil {
		rt.profile = profile
	}
}

// recordBeat keeps first-of-kind milestones only (the agent fires
// first_success on every success) and persists each new one.
func (rt *funRuntime) recordBeat(kind personality.BeatType, note, sessionID string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.beats.HasMilestone(kind) {
		return
	}
	if r := []rune(note); len(r) > 200 {
		note = string(r[:200]) + "…"
	}
	rt.beats.RecordBeat(kind, note, sessionID)
	if path := rt.arcPath(); path != "" {
		if err := rt.beats.SaveToFile(path); err != nil {
			log.Printf("personality: save relationship arc: %v", err)
		}
	}
}

// funBeatRecorder adapts the runtime to agent.BeatRecorder.
type funBeatRecorder struct{ rt *funRuntime }

var _ agent.BeatRecorder = funBeatRecorder{}

func (b funBeatRecorder) RecordBeat(beatType, contextText, sessionID string) {
	if b.rt != nil {
		b.rt.recordBeat(personality.BeatType(beatType), contextText, sessionID)
	}
}

const frustrationWindow = 5 * time.Minute

// observe feeds one user message to the detectors and prepares the
// directives for the turn it starts. Duplicate deliveries of the same
// message within two seconds are ignored.
func (rt *funRuntime) observe(sessionID, input string) {
	input = strings.TrimSpace(input)
	if input == "" || strings.HasPrefix(input, "/") {
		return
	}
	now := rt.clock()
	rt.mu.Lock()
	if t := rt.turns[sessionID]; t != nil && t.input == input && now.Sub(t.at) < 2*time.Second {
		rt.mu.Unlock()
		return
	}
	turn := &funTurn{input: input, at: now}
	rt.turns[sessionID] = turn
	coldStart := rt.coldStart
	rt.mu.Unlock()
	if rt.Level() == personality.LevelOff {
		return
	}
	rt.style.Observe(input)
	rt.observed.Add(1)
	rt.blindSpot.Observe(input)
	rt.frustration.Observe(input)

	var directives []string
	if rt.cooking.Triggered(input) {
		directives = append(directives, fmt.Sprintf("Cooking mode: the user called for the kitchen brigade. Open your reply with this line, verbatim, on its own line (once per turn): %q. Keep the kitchen voice to that line, then do the work.", rt.cooking.Acknowledge()))
	}
	if w := rt.blindSpot.NextWarning(); w != "" {
		directives = append(directives, "Blind-spot heads-up (mention it once, gently, if it fits): "+w)
	}
	if coldStart != nil && coldStart.IsColdStart() {
		profile, err := coldStart.ProcessFirstResponse(input)
		if err != nil {
			log.Printf("personality: cold start: %v", err)
		}
		if profile != nil {
			rt.mu.Lock()
			rt.profile = profile
			rt.mu.Unlock()
			directives = append(directives, "This is the first session with this user and you know nothing about them yet. Answer, then ask in one short sentence what they are working on and how they like to work.")
		}
	}
	if h := now.Hour(); h < 5 {
		rt.recordBeat(personality.BeatLateNight, "first late-night session", sessionID)
	}
	if rt.frustration.IsHot(frustrationWindow) {
		rt.recordBeat(personality.BeatFrustration, "first frustration signal", sessionID)
	}
	rt.mu.Lock()
	turn.directives = directives
	rt.mu.Unlock()
}

// directives is the per-turn personality block for one session.
func (rt *funRuntime) directives(sessionID string, fm *features.Manager) string {
	var parts []string
	if rt.Level() != personality.LevelOff {
		rt.mu.Lock()
		if t := rt.turns[sessionID]; t != nil {
			parts = append(parts, t.directives...)
		}
		profile := rt.profile
		rt.mu.Unlock()
		if rt.frustration.IsHot(frustrationWindow) {
			parts = append(parts, "The user seems frustrated. Be concise, direct, and skip preamble. Match their urgency without panic.")
		}
		communication := ""
		if style := rt.inferredStyle(); style != nil {
			communication = string(style.Communication)
		} else if profile != nil {
			communication = profile.CommunicationStyle
		}
		switch personality.CommunicationStyle(communication) {
		case personality.CommDirect:
			parts = append(parts, "Be direct and concise in your responses.")
		case personality.CommVerbose:
			parts = append(parts, "The user prefers detailed explanations and thoroughness.")
		case personality.CommContextual:
			parts = append(parts, "Provide context and reasoning alongside your answers.")
		}
	}
	parts = append(parts, promptFlagSections(fm, sessionID)...)
	return strings.Join(parts, "\n")
}

// promptFlagTag is the features.toml tag that turns a flag into a prompt
// section: when the flag is enabled for the session, the tag's text joins
// the system prompt. Rollout percentages give per-session A/B splits.
const promptFlagTag = "prompt"

func promptFlagSections(fm *features.Manager, sessionID string) []string {
	if fm == nil {
		return nil
	}
	var out []string
	for _, f := range fm.SortedList() {
		text := strings.TrimSpace(f.Tags[promptFlagTag])
		if text != "" && fm.Enabled(f.Name, features.EvalContext{Subject: sessionID}) {
			out = append(out, text)
		}
	}
	return out
}

// countPromptFlags returns how many flags carry a prompt section.
func countPromptFlags(fm *features.Manager) int {
	if fm == nil {
		return 0
	}
	n := 0
	for _, f := range fm.List() {
		if strings.TrimSpace(f.Tags[promptFlagTag]) != "" {
			n++
		}
	}
	return n
}

// checkDrift folds the session's metrics into the behavioural baseline and
// logs findings, as `overkill run` does. Thresholds come from [drift].
func (rt *funRuntime) checkDrift(a *agent.Agent, dc config.DriftConfig) {
	rt.mu.Lock()
	home := rt.home
	rt.mu.Unlock()
	if home == "" || a == nil {
		return
	}
	toolCalls, errs, _, turns, _ := a.SessionMetrics()
	if turns == 0 {
		return
	}
	sample := map[drift.Metric]float64{
		drift.MetricToolCallsPerTurn: float64(toolCalls) / float64(turns),
		drift.MetricErrorRate:        float64(errs),
		drift.MetricSessionLength:    float64(turns),
	}
	store := drift.NewStore(filepath.Join(home, "drift", "baseline.json"))
	baseline, err := store.Load()
	if err != nil || baseline == nil {
		return
	}
	findings := baseline.Compare(sample, drift.CompareOptions{Threshold: dc.Threshold(), MinSessions: dc.MinSessions()})
	summary := ""
	if len(findings) > 0 {
		summary = drift.FormatFindings(findings)
		log.Printf("drift: %s", summary)
	}
	baseline.Fold(sample)
	_ = store.Save(baseline)
	rt.mu.Lock()
	rt.driftChecks++
	if summary != "" {
		rt.lastDrift = summary
	}
	rt.mu.Unlock()
}

// ── Session wiring ────────────────────────────────────────────────────

// attachExclusives wires the personality runtime into a session agent:
// BeatRecorder, the per-turn personality block (cooking, frustration
// mirroring, style, blind spots, cold start, prompt-flag sections), the
// behaviour drift check and the intent (plan-versus-codebase) drift check
// for the session's workspace folder. Called from createAgent with s.mu
// held.
func (s *Server) attachExclusives(a *agent.Agent, sessionID, workspace string, hookRegistry *hooks.Registry) {
	if a == nil {
		return
	}
	rt := s.funRT()
	fm := s.featureMgr
	dc := config.DefaultDriftConfig()
	if s.cfg != nil {
		dc = s.cfg.Drift
	}
	goalReader, planReader := s.dashboardGoalReader, s.dashboardPlanReader
	a.SetBeatRecorder(funBeatRecorder{rt: rt})
	a.SetPersonalityProvider(func() string { return rt.directives(sessionID, fm) })
	if hookRegistry != nil {
		_ = hookRegistry.Register(hooks.Hook{
			Name:  "drift.per-turn-check",
			Point: hooks.AfterTurn,
			Fn: func(ctx context.Context, _ hooks.Event) (context.Context, error) {
				rt.checkDrift(a, dc)
				rt.mu.Lock()
				home := rt.home
				rt.mu.Unlock()
				rt.intent.checkIntentAsync(intentInputs{sessionID: sessionID, workspace: workspace, home: home, cfg: dc, goal: goalReader, plan: planReader})
				return ctx, nil
			},
		})
	}
}

// observeTurnInput feeds a user message arriving through the chat entry
// points (agent.send, /stream, /sse) to the personality detectors. No-op
// until the first session agent exists.
func (s *Server) observeTurnInput(sessionID, message string) {
	if rt := s.funRTIfReady(); rt != nil {
		rt.observe(sessionID, message)
	}
}

// ── RPC ───────────────────────────────────────────────────────────────

func (s *Server) handleFunRPC(_ context.Context, method string, params json.RawMessage) (interface{}, *RPCError) {
	switch method {
	case "fun.fact":
		return s.handleFunFact(params)
	case "fun.quote":
		return s.handleFunQuote(params)
	case "personality.status":
		return s.handlePersonalityStatus()
	case "exclusives.status":
		return s.handleExclusivesStatus()
	}
	return nil, &RPCError{Code: MethodNotFound, Message: "unknown method: " + method}
}

func decodeOptional(params json.RawMessage, v interface{}) *RPCError {
	if len(params) == 0 || string(params) == "null" {
		return nil
	}
	if err := json.Unmarshal(params, v); err != nil {
		return &RPCError{Code: InvalidParams, Message: err.Error()}
	}
	return nil
}

func (s *Server) handleFunFact(params json.RawMessage) (interface{}, *RPCError) {
	var p struct {
		Category string `json:"category,omitempty"`
	}
	if err := decodeOptional(params, &p); err != nil {
		return nil, err
	}
	s.mu.RLock()
	rt := s.funRT()
	s.mu.RUnlock()
	category := strings.ToLower(strings.TrimSpace(p.Category))
	if category == "" {
		category = personality.FunFactCategoryForHour(rt.clock().Hour())
	}
	fact := rt.facts.Pick(category)
	return map[string]interface{}{"fact": fact.Fact, "category": fact.Category}, nil
}

func (s *Server) handleFunQuote(params json.RawMessage) (interface{}, *RPCError) {
	var p struct {
		Situation string `json:"situation,omitempty"`
	}
	if err := decodeOptional(params, &p); err != nil {
		return nil, err
	}
	s.mu.RLock()
	rt := s.funRT()
	s.mu.RUnlock()
	if rt.Level() == personality.LevelOff {
		return map[string]interface{}{"available": false}, nil
	}
	q, category, ok := rt.quotes.Pick(p.Situation)
	if !ok {
		return map[string]interface{}{"available": false}, nil
	}
	film, year := personality.SplitFilm(q.Film)
	out := map[string]interface{}{"line": q.Line, "film": film, "category": string(category)}
	if year > 0 {
		out["year"] = year
	}
	return out, nil
}

type personalityMilestone struct {
	Kind string `json:"kind"`
	At   string `json:"at"`
	Note string `json:"note"`
}

type personalityFingerprint struct {
	Family        string `json:"family"`
	ContextWindow int    `json:"context_window"`
}

type personalityStyle struct {
	Verbosity string `json:"verbosity,omitempty"`
	Depth     string `json:"depth,omitempty"`
	Urgency   string `json:"urgency,omitempty"`
	Formality string `json:"formality,omitempty"`
}

type personalityCooking struct {
	Active bool `json:"active"`
	Count  int  `json:"count"`
}

type personalityStatus struct {
	Level       string                  `json:"level"`
	Language    string                  `json:"language"`
	Cooking     personalityCooking      `json:"cooking"`
	Milestones  []personalityMilestone  `json:"milestones"`
	Fingerprint *personalityFingerprint `json:"fingerprint"`
	Style       *personalityStyle       `json:"style"`
}

func levelName(l personality.Level) string {
	switch l {
	case personality.LevelSubtle:
		return "subtle"
	case personality.LevelWitty:
		return "witty"
	case personality.LevelFull:
		return "full"
	default:
		return "off"
	}
}

func (s *Server) handlePersonalityStatus() (interface{}, *RPCError) {
	s.mu.RLock()
	rt := s.funRT()
	language := ""
	model := ""
	if s.cfg != nil {
		language = s.cfg.Personality.Language
		model = s.cfg.Agent.DefaultModel
	}
	s.mu.RUnlock()
	if language == "" {
		language = "en"
	}
	count, active := rt.cooking.CookingStats()
	out := personalityStatus{
		Level:      levelName(rt.Level()),
		Language:   language,
		Cooking:    personalityCooking{Active: active, Count: count},
		Milestones: []personalityMilestone{},
	}
	for _, b := range rt.beats.State().Beats {
		out.Milestones = append(out.Milestones, personalityMilestone{Kind: string(b.Type), At: b.Timestamp.UTC().Format(time.RFC3339), Note: b.Context})
	}

	rt.mu.Lock()
	home, profile := rt.home, rt.profile
	rt.mu.Unlock()
	tracker := personality.NewFingerprintTracker()
	var fp *personality.ModelFingerprint
	if home != "" {
		// Written by the recalibration probe each time a session agent starts.
		if err := tracker.LoadFromFile(filepath.Join(home, "memories", "model_fingerprint.json")); err == nil {
			fp = tracker.Current()
		}
	}
	if fp == nil && strings.TrimSpace(model) != "" {
		fp = tracker.Detect(model)
	}
	if fp != nil && fp.Family != "" {
		out.Fingerprint = &personalityFingerprint{Family: fp.Family, ContextWindow: fp.ContextWindow}
	}

	style := personalityStyle{}
	if profile != nil {
		style = personalityStyle{Verbosity: profile.VerbosityPreference, Depth: profile.TechnicalDepth, Urgency: profile.UrgencyBaseline, Formality: profile.ToneTolerance}
	}
	if current := rt.inferredStyle(); current != nil {
		switch current.Communication {
		case personality.CommDirect:
			style.Verbosity = "terse"
		case personality.CommVerbose:
			style.Verbosity = "verbose"
		case personality.CommContextual:
			style.Verbosity = "moderate"
		}
	}
	if style != (personalityStyle{}) {
		out.Style = &style
	}
	return out, nil
}

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/api"
	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
	"github.com/Sahaj-Tech-ltd/overkill/internal/browser"
	"github.com/Sahaj-Tech-ltd/overkill/internal/checkpoint"
	"github.com/Sahaj-Tech-ltd/overkill/internal/compaction"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/coordination"
	"github.com/Sahaj-Tech-ltd/overkill/internal/cost"
	"github.com/Sahaj-Tech-ltd/overkill/internal/cron"
	"github.com/Sahaj-Tech-ltd/overkill/internal/extensions"
	"github.com/Sahaj-Tech-ltd/overkill/internal/hooks"
	"github.com/Sahaj-Tech-ltd/overkill/internal/introspection"
	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/learning"
	"github.com/Sahaj-Tech-ltd/overkill/internal/lsp"
	"github.com/Sahaj-Tech-ltd/overkill/internal/memory"
	"github.com/Sahaj-Tech-ltd/overkill/internal/multimodal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/personality"
	"github.com/Sahaj-Tech-ltd/overkill/internal/pipeline"
	"github.com/Sahaj-Tech-ltd/overkill/internal/plan"
	"github.com/Sahaj-Tech-ltd/overkill/internal/playbooks"
	"github.com/Sahaj-Tech-ltd/overkill/internal/plugin/pluginhost"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/Sahaj-Tech-ltd/overkill/internal/skills"
	"github.com/Sahaj-Tech-ltd/overkill/internal/speculative"
	syncpkg "github.com/Sahaj-Tech-ltd/overkill/internal/sync"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tags"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tasks"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools/imagegen"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools/mediagen"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools/messaging"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools/tts"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls"
	"github.com/Sahaj-Tech-ltd/overkill/internal/web"
)

// runtimeServices is the common CLI/TUI/serve assembly. Shared stores are
// application-owned; BuildSession supplies every identity/workspace-dependent
// dependency afresh. It never changes process cwd or a shared current ID.
type runtimeServices struct {
	Compaction   *compaction.HistoryFactory
	cfg          *config.Config
	database     *sql.DB
	home         string
	base         tools.FactoryDeps
	Goals        *agent.GoalStore
	Tasks        *tasks.Store
	Learning     *learning.Store
	Cost         cost.Tracker
	Memo         *personality.MemoEngine
	Alarm        tools.AlarmGateway
	Coordination *coordination.Store
	FlowQueue    *agent.FlowQueue
	Canvas       *web.CanvasStore
	// Plugins runs installed plugins (nil when plugins.enabled = false).
	// Nothing starts until an API server's StartBackground or a one-shot
	// command starts it.
	Plugins *pluginhost.Host
}

func newRuntimeServices(cfg *config.Config, database *sql.DB, home string) (*runtimeServices, error) {
	if cfg == nil {
		cfg = config.Default()
	}
	if err := cfg.Security.ValidateSupported(); err != nil {
		return nil, err
	}
	if home == "" {
		return nil, fmt.Errorf("runtime: configuration directory required")
	}
	services := &runtimeServices{cfg: cfg, database: database, home: home, Tasks: tasks.NewStore(filepath.Join(home, "tasks")), Plugins: pluginhost.New(cfg)}
	compactionCtx, stopCompaction := context.WithTimeout(context.Background(), 10*time.Second)
	historyFactory, historyErr := compaction.NewHistoryFactory(compactionCtx, cfg.Compaction, database)
	stopCompaction()
	if historyErr != nil {
		return nil, fmt.Errorf("runtime: %w", historyErr)
	}
	services.Compaction = historyFactory
	base := tools.FactoryDeps{
		PlaybooksStore:     playbooks.NewStore(filepath.Join(home, "playbooks")),
		LearningsQuerier:   plan.NewLearningsStore(filepath.Join(home, "learnings")),
		FailHypoQuerier:    journal.NewFailedHypothesisStore(filepath.Join(home, "failed_hypotheses")),
		MultimodalRegistry: multimodal.DefaultRegistry(nil),
		ArchitectureWall:   walls.NewArchitectureWall(walls.ArchitectureConfig{}),
		RegressionBank:     walls.NewRegressionBank(walls.NewMemRegressionStore(), nil),
		IntrospectDir:      filepath.Join(home, "introspection"), SkillExtractDir: filepath.Join(home, "skills"),
		BrowserPolicy: tools.BrowserHostPolicy{Allowed: cfg.Browser.AllowedHosts, Blocked: cfg.Browser.BlockedHosts},
	}
	var err error
	base.ACPRemotes, err = configuredACPPeers(cfg.ACP.Peers)
	if err != nil {
		return nil, err
	}
	base.TagsManager, err = tags.NewManager(tagsStorePath(home))
	if err != nil {
		return nil, fmt.Errorf("runtime: tags: %w", err)
	}
	base.StandingOrdersStore, err = automation.NewOrdersFile(filepath.Join(home, "standing-orders.jsonl"))
	if err != nil {
		return nil, fmt.Errorf("runtime: standing orders: %w", err)
	}
	if database != nil {
		// Runtime services may be constructed directly on a fresh owned pool.
		// Initialize the canonical session schema before stores with session FKs.
		if _, err := session.NewPostgresStore(database); err != nil {
			return nil, fmt.Errorf("runtime: sessions: %w", err)
		}
		initCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		services.Coordination, err = coordination.NewStore(initCtx, database)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("runtime: coordination: %w", err)
		}
		services.Canvas = web.NewCanvasStore(database)
		canvasCtx, stopCanvas := context.WithTimeout(context.Background(), 10*time.Second)
		err = services.Canvas.Migrate(canvasCtx)
		stopCanvas()
		if err != nil {
			return nil, fmt.Errorf("runtime: canvas: %w", err)
		}
		services.FlowQueue, err = agent.NewFlowQueue(database, 5*time.Minute)
		if err != nil {
			return nil, err
		}
		services.Goals, err = agent.NewGoalStore(database)
		if err != nil {
			return nil, err
		}
		services.Learning, err = learning.NewStore(database, 1000)
		if err != nil {
			return nil, err
		}
		services.Cost, err = cost.NewPostgresTracker(database, cfg.Cost)
		if err != nil {
			return nil, err
		}
		base.AutomationLister, err = automation.NewPostgresSOPStore(database)
		if err != nil {
			return nil, err
		}
		base.CronLister, err = cron.NewPostgresJobStore(database)
		if err != nil {
			return nil, err
		}
		regressions, err := walls.NewPostgresRegressionStore(database)
		if err != nil {
			return nil, err
		}
		base.RegressionBank = walls.NewRegressionBank(regressions, nil)
	}
	services.Memo = personality.NewMemoEngine(database)
	if gw, err := newDaemonAlarmGateway(); err == nil {
		services.Alarm = gw
	}
	if describer, _ := buildVisionDescriber(cfg); describer != nil {
		base.VisionDescriber = describer
	}
	base.OuroborosWall = walls.NewOuroborosWall(walls.OuroborosConfig{})
	if cfg.Ouroboros.Enabled {
		options := cfg.Ouroboros
		key := options.APIKey
		if key == "" {
			key = os.Getenv(providerEnvVar(options.Provider))
		}
		if key == "" || options.Provider == "" {
			return nil, fmt.Errorf("runtime: enabled Ouroboros requires a provider and credentials")
		}
		provider, err := providers.NewProvider(providers.FactoryConfig{Name: options.Provider, Type: options.Provider, APIKey: key, BaseURL: options.BaseURL})
		if err != nil {
			return nil, fmt.Errorf("runtime: Ouroboros provider initialization failed")
		}
		base.OuroborosWall = walls.NewOuroborosWall(walls.OuroborosConfig{Enabled: true, Provider: provider, Model: options.Model, StrictMode: options.StrictMode, SystemPrompt: options.SystemPrompt})
	}
	services.base = base
	return services, nil
}

func (r *runtimeServices) BuildSession(ctx context.Context, sess *session.Session) (*api.SessionRuntime, error) {
	if err := r.cfg.Security.ValidateSupported(); err != nil {
		return nil, err
	}
	bound, err := api.CanonicalSession(sess)
	if err != nil {
		return nil, err
	}
	deps, runtime, err := r.bindSession(ctx, bound)
	if err != nil {
		return nil, err
	}
	runtime.Tools = tools.NewDefaultRegistry(deps)
	return runtime, nil
}

func (r *runtimeServices) bindSession(ctx context.Context, sess *session.Session) (tools.FactoryDeps, *api.SessionRuntime, error) {
	if err := r.cfg.Security.ValidateSupported(); err != nil {
		return tools.FactoryDeps{}, nil, err
	}
	if err := ctx.Err(); err != nil {
		return tools.FactoryDeps{}, nil, err
	}
	sess, err := api.CanonicalSession(sess)
	if err != nil {
		return tools.FactoryDeps{}, nil, err
	}
	id, workspace := sess.ID, sess.Folder
	hookRegistry, err := hooks.NewRegistryFromDir(filepath.Join(r.home, "hooks"))
	if err != nil {
		return tools.FactoryDeps{}, nil, fmt.Errorf("runtime: user hooks: %w", err)
	}
	verifierCtx, stopVerifier := context.WithCancel(context.Background())
	var verifierOpts []verifierOption
	if tq := r.cfg.TestQuality; tq.IsEnabled() {
		verifierOpts = append(verifierOpts, withTestQuality(walls.NewTestQualityWall(walls.TestQualityConfig{Enabled: true, MinCoverage: tq.MinCoverage, RequireTests: tq.RequireTests, StrictMode: tq.StrictMode})))
	}
	verifier, err := newVerifierAdapter(verifierCtx, workspace, verifierOpts...)
	if err != nil {
		stopVerifier()
		return tools.FactoryDeps{}, nil, err
	}
	boundSuccessfully := false
	defer func() {
		if !boundSuccessfully {
			stopVerifier()
		}
	}()
	deps := r.base
	deps.CWD = workspace
	// Introspection notes are per workspace (introspection.WorkspaceDir).
	deps.IntrospectDir = introspection.WorkspaceDir(r.home, workspace)
	if deps.Sandbox, err = sessionSandbox(ctx, r.cfg, workspace); err != nil {
		return tools.FactoryDeps{}, nil, fmt.Errorf("runtime: %w", err)
	}
	deps.DisableBashValidators = !r.cfg.Security.BashValidatorsEnabled()
	deps.Canvas = nil
	canvasBound := false
	boundCanvas := r.Canvas
	if boundCanvas != nil {
		_, canvasErr := boundCanvas.Get(ctx, id)
		if canvasErr != nil && !errors.Is(canvasErr, web.ErrCanvasSessionNotFound) {
			return tools.FactoryDeps{}, nil, fmt.Errorf("runtime: canvas binding: %w", canvasErr)
		}
		canvasBound = canvasErr == nil
	}
	if canvasBound {
		// Capture canonical application identity. A model cannot retarget this store
		// or recursively enter API admission while its model turn already owns it.
		deps.Canvas = func(callCtx context.Context, action, line string) (json.RawMessage, error) {
			var state web.CanvasState
			var err error
			switch action {
			case "state":
				state, err = boundCanvas.Get(callCtx, id)
			case "apply":
				state, err = boundCanvas.Apply(callCtx, id, line)
			case "reset":
				state, err = boundCanvas.Reset(callCtx, id)
			default:
				return nil, fmt.Errorf("unsupported canvas action")
			}
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"state": state})
		}
	}

	var coordinationCurrent func(context.Context) (bool, error)
	if r.Coordination != nil {
		peer, err := r.Coordination.PeerForSession(ctx, id)
		if err != nil && !errors.Is(err, coordination.ErrNotFound) {
			return tools.FactoryDeps{}, nil, err
		}
		if err == nil {
			if peer.Workspace != workspace {
				return tools.FactoryDeps{}, nil, fmt.Errorf("runtime: coordination workspace mismatch")
			}
			coordTools, current, err := r.sessionCoordinationTools(ctx, id, peer)
			if err != nil {
				return tools.FactoryDeps{}, nil, err
			}
			coordinationCurrent = current
			deps.ExtraTools = append(append([]tools.Tool(nil), deps.ExtraTools...), coordTools...)
			deps.ExtraTools = append(deps.ExtraTools, tools.NewCoordinationContractTool(r.Coordination, peer.ID))
			deps.ExecutionGuard = tools.NewCoordinationExecutionGuard(r.Coordination, peer.ID, workspace)
		}
	}
	if r.Compaction != nil && r.Compaction.Store != nil {
		deps.ExtraTools = append(deps.ExtraTools, tools.NewDAGMemoryTools(r.Compaction.Store, id)...)
	}
	deps.ProjectRootResolver = func() string { return workspace }
	deps.CheckpointSessionFn = func() string { return id }
	deps.SessionIDProvider = sessIDProvider(func() string { return id })
	deps.AlarmSessionFn = func() string { return id }
	deps.LearnRecorder = skills.NewLearnTrigger(0, nil)
	// Stage autocommits follow [autocommit]; config.update switches them live.
	deps.AutoCommitter = automation.NewAutoCommitter(workspace, nil, r.cfg.AutoCommit.Stages())
	deps.AutoCommitter.SetTimeout(time.Duration(r.cfg.AutoCommit.TimeoutOrDefault()) * time.Second)
	// Per-session git snapshots under refs/overkill/snapshots/<id>/ (never the
	// user's branch); [git_snapshots] enables the automatic pre-tool ones.
	gitSnapshots := agent.NewSessionCheckpointManager(workspace, id, r.cfg.GitSnapshots.KeepOrDefault(), r.cfg.GitSnapshots.Enabled)
	deps.TasksStore = &sessionTasks{store: r.Tasks, id: id}
	deps.SegmentsStore = memory.NewSegmentStore(filepath.Join(r.home, "segments", id), workspace)
	deps.PipelineRunner = &pipelineRunnerAdapter{exec: pipeline.NewExecutor(pipeline.Config{})}
	recorder := journal.NewFlightRecorder(filepath.Join(r.home, "journal"), id)
	deps.JournalQuerier = recorder
	deps.JournalReader = recorder
	plans := plan.NewStore(filepath.Join(r.home, "plans"), id)
	if _, err := plans.Load(); err != nil {
		return tools.FactoryDeps{}, nil, err
	}
	deps.PlanQuerier = plans
	deps.CheckpointManager, err = checkpoint.NewSessionManager(filepath.Join(r.home, "checkpoints"), 5, workspace, id)
	if err != nil {
		return tools.FactoryDeps{}, nil, err
	}
	if r.Goals != nil {
		deps.GoalQuerier = tools.NewSessionGoalQuerier(goalStoreAdapter{r.Goals}, func() string { return id })
	}
	if r.Alarm != nil {
		deps.AlarmGateway = &sessionAlarms{gateway: r.Alarm, id: id}
	}
	// LSP subprocesses belong to the session, not this assembly request.
	// Cancellation still aborts assembly until readiness has completed.
	lspCtx, stopLSP := context.WithCancel(context.Background())
	deps.LSPManager = lsp.NewManager(r.cfg.LSP, workspace)
	abortLSPStartup := context.AfterFunc(ctx, stopLSP)
	lspErr := deps.LSPManager.Start(lspCtx)
	abortLSPStartup()
	if lspErr == nil {
		lspErr = ctx.Err()
	}
	if lspErr != nil {
		deps.LSPManager.Stop()
		stopLSP()
		return tools.FactoryDeps{}, nil, fmt.Errorf("runtime: LSP startup: %w", lspErr)
	}
	defer func() {
		if !boundSuccessfully {
			deps.LSPManager.Stop()
			stopLSP()
		}
	}()
	deps.LSPQuerier = newLSPManagerAdapter(deps.LSPManager)
	options := browser.Options{Headless: r.cfg.Browser.Headless, Visible: !r.cfg.Browser.Headless, ChromePath: r.cfg.Browser.ChromePath, UserAgent: r.cfg.Browser.UserAgent, Timeout: r.cfg.Browser.Timeout}
	deps.BrowserManager = browser.NewManager(options)
	deps.DevBrowserManager = newDevBrowserManager()
	subagents := setupSubagentSystemForWorkspace(r.cfg, workspace)
	deps.SubagentManager = subagents.Manager
	// Contracts with isolation:"worktree" run in their own git worktree
	// (§8.5). No-op outside git repositories.
	wt := resolveWorktreeManager(workspace)
	newParallelRunner(wt, subagents.Manager, workspace)
	// LATS races (lats_race, /lats), desktop-started contracts and the
	// file-conflict view for this session.
	orch := newOrchestration(r.cfg, id, workspace, subagents.Manager, wt)
	deps.LATSRacer = orch
	deps.ExtraTools = append(deps.ExtraTools, tts.New(r.cfg.TTS), messaging.New(r.cfg.Gateways), imagegen.New(r.cfg.ImageGen), mediagen.NewVideoTool(r.cfg.MediaGen, workspace), mediagen.NewMusicTool(r.cfg.MediaGen))
	completionAuditor, stopAudit := newCompletionAuditor(r.cfg, workspace)
	sessionExtensions := extensions.NewConfiguredManager(skillRegistry, r.cfg, r.home)
	sessionExtensions.AddBackend(extensions.NewHooksBackend(hookRegistry))
	var once sync.Once
	runtime := &api.SessionRuntime{CheckCurrent: coordinationCurrent, ExtensionsManager: sessionExtensions, CompletionAuditor: completionAuditor, Hooks: hookRegistry, PostWriteVerifier: verifier, CheckpointSnapshotter: &checkpointSnapshotterAdapter{mgr: deps.CheckpointManager}, GoalStore: r.Goals, SubagentManager: &subagentManagerAdapter{mgr: subagents.Manager}, Orchestration: orch, GitSnapshots: gitSnapshots, AutoCommitter: deps.AutoCommitter, BtwMaxToolRounds: r.cfg.Btw.MaxToolRoundsOrDefault(), BtwMaxTokens: r.cfg.Btw.MaxAnswerTokens, Cleanup: func() {
		once.Do(func() {
			orch.Close()
			stopAudit()
			stopVerifier()
			for _, child := range subagents.Manager.ActiveChildren() {
				if child.Cancel != nil {
					child.Cancel()
				}
			}
			for _, childID := range subagents.Manager.AutonomousList() {
				subagents.Manager.AutonomousCancel(childID)
			}
			deps.LSPManager.Stop()
			stopLSP()
			deps.BrowserManager.Close()
			deps.DevBrowserManager.Shutdown()
		})
	}}
	runtime.ConfigureAgent = sessionContextConfigurator(sessionAgentConfigurator(r.home), contextEngineEnv{cfg: r.cfg, home: r.home, workspace: workspace, orders: sharedOrders(r.base.StandingOrdersStore)})
	if r.Compaction != nil {
		runtime.HistoryCompactorFactory = func(provider providers.Provider) (agent.HistoryCompactor, bool, error) {
			return r.Compaction.Build(provider, id)
		}
	}
	runtime.EvolutionFactory = func(provider providers.Provider) (*learning.Engine, error) {
		return api.NewSessionEvolution(r.cfg, r.home, sess, provider, r.Cost)
	}
	if r.FlowQueue != nil {
		model, provider := sess.Model, sess.Provider
		if model == "" {
			model = r.cfg.Agent.DefaultModel
		}
		if provider == "" {
			provider = r.cfg.Agent.DefaultProvider
		}
		runtime.FlowStore = r.FlowQueue.Bind(id, workspace, model, provider)
	}
	boundSuccessfully = true
	return deps, runtime, nil
}

func (r *runtimeServices) APIConfig(store session.Store) api.ServerConfig {
	var syncManager *syncpkg.Manager
	if r.cfg.Sync.AutoPush && r.cfg.Sync.Backend != "" {
		if backend, err := syncpkg.NewBackend(r.cfg.Sync); err == nil && backend != nil {
			syncManager = syncpkg.NewManager(store, backend)
		}
	}
	var goalReader func(context.Context, string) (*agent.Goal, error)
	var goalControls api.GoalController
	if r.Goals != nil {
		goalReader = r.Goals.Get
		goalControls = r.Goals
	}
	return api.ServerConfig{FlowQueue: r.FlowQueue, DashboardGoalReader: goalReader, GoalControls: goalControls, DashboardPlanReader: func(_ context.Context, id string) (*plan.Plan, error) {
		return plan.NewStore(filepath.Join(r.home, "plans"), id).Load()
	}, CoordStore: r.Coordination, Canvas: r.Canvas, Config: r.cfg, SessionStore: store, SessionRuntimeFactory: r.BuildSession, SkillsRegistry: skillRegistry, DB: r.database, TasksStore: &api.TasksStoreAdapter{S: r.Tasks}, LearningStore: r.Learning, CostTracker: r.Cost, MemoEngine: r.Memo, FeatureManager: featureMgr, FeaturesPath: featuresTOMLPath(), ExtensionsManager: extensionsMgr, ReadCache: speculative.NewReadCache(speculative.Options{}), SyncManager: syncManager, HotReloadBus: hotReloadBus, GatewayVision: r.base.VisionDescriber, PluginHost: r.Plugins}
}

// sessionTasks keeps normal agent tools within their owning session. The
// explicit cross-session sidebar API remains available to the human user.
type sessionTasks struct {
	store *tasks.Store
	id    string
}

func (s *sessionTasks) Open(id, intent string) (*tasks.Task, error) {
	if id != s.id {
		return nil, fmt.Errorf("tasks: session mismatch")
	}
	return s.store.Open(s.id, intent)
}
func (s *sessionTasks) Get(id string) (*tasks.Task, error) {
	task, err := s.store.Get(id)
	if err != nil {
		return nil, err
	}
	if task == nil || task.SessionID != s.id {
		return nil, fmt.Errorf("tasks: task not found in session")
	}
	return task, nil
}
func (s *sessionTasks) SetStatus(id string, status tasks.Status) (*tasks.Task, error) {
	if _, err := s.Get(id); err != nil {
		return nil, err
	}
	return s.store.SetStatus(id, status)
}
func (s *sessionTasks) LinkCommit(id, sha string) (*tasks.Task, error) {
	if _, err := s.Get(id); err != nil {
		return nil, err
	}
	return s.store.LinkCommit(id, sha)
}
func (s *sessionTasks) AppendNote(id, note string) (*tasks.Task, error) {
	if _, err := s.Get(id); err != nil {
		return nil, err
	}
	return s.store.AppendNote(id, note)
}
func (s *sessionTasks) All() ([]*tasks.Task, error) {
	all, err := s.store.All()
	if err != nil {
		return nil, err
	}
	out := []*tasks.Task{}
	for _, task := range all {
		if task.SessionID == s.id {
			out = append(out, task)
		}
	}
	return out, nil
}
func (s *sessionTasks) OpenTasks() ([]*tasks.Task, error) {
	all, err := s.All()
	if err != nil {
		return nil, err
	}
	out := []*tasks.Task{}
	for _, task := range all {
		if !task.IsTerminal() {
			out = append(out, task)
		}
	}
	return out, nil
}

type sessionAlarms struct {
	gateway tools.AlarmGateway
	id      string
}

func (s *sessionAlarms) Set(alarm *automation.Alarm) error {
	if alarm == nil || alarm.SessionID != s.id {
		return fmt.Errorf("alarm: session mismatch")
	}
	return s.gateway.Set(alarm)
}
func (s *sessionAlarms) List() []*automation.Alarm {
	out := []*automation.Alarm{}
	for _, alarm := range s.gateway.List() {
		if alarm.SessionID == s.id {
			out = append(out, alarm)
		}
	}
	return out
}
func (s *sessionAlarms) Cancel(id string) bool {
	for _, alarm := range s.List() {
		if alarm.ID == id {
			return s.gateway.Cancel(id)
		}
	}
	return false
}

// tagsStorePath keeps tags in <home>/tags/tags.jsonl. Doctor's directory check
// creates <home>/tags as a folder; older runtimes wrote a file at that path,
// which is moved inside on first use.
func tagsStorePath(home string) string {
	dir := filepath.Join(home, "tags")
	file := filepath.Join(dir, "tags.jsonl")
	if info, err := os.Stat(dir); err == nil && info.Mode().IsRegular() {
		legacy := dir + ".legacy"
		if os.Rename(dir, legacy) == nil {
			if os.MkdirAll(dir, 0o750) == nil {
				_ = os.Rename(legacy, file)
			}
		}
	}
	return file
}

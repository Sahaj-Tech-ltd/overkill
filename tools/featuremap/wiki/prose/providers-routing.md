This page covers how Overkill talks to model vendors, how it picks a model, and how it meters what the calls cost. Every vendor sits behind one small interface, [[go:internal/providers.Provider]], with four methods: Name, Complete, Stream and Models ([[file:internal/providers/types.go#L8-L13]]). Requests, messages, tool calls, usage and stream chunks are shared types in the same file, so the agent loop never sees vendor wire formats.

## Building a provider

[[go:internal/providers.NewProvider]] is the factory every runtime path uses. When a provider's auth type is oauth and no key is set, it fills the key from [[go:internal/providers.ResolveOAuthAPIKey]]. It then builds the concrete client in [[go:internal/providers.newProviderRaw]]. A configured base URL overrides the endpoint of the OpenAI, OpenAI-compatible, Anthropic and Gemini clients (Vertex and Bedrock read it as region metadata instead), and custom headers are applied last ([[file:internal/providers/factory.go#L19-L57]]). [[go:internal/providers.newProviderRaw]] refuses a vendor that needs a key when none is given, and names the environment variable to set. It then switches on the type: openai, anthropic, gemini, deepseek (OpenAI-compatible with a canonical base URL), ollama, openrouter and so on. Each falls back to a built-in model list when the config lists none ([[file:internal/providers/factory.go#L59-L110]]).

The desktop server builds the whole provider map from the providers table when a session's agent is created. It then takes the session's provider and model, filling an empty one from the default provider or [[cfg:agent.default_model]], and fails when that provider was not built ([[file:internal/api/handlers.go#L1347-L1373]]).

## Failover

[[cfg:agent.fallback_models]] lists provider-and-model pairs to try when the primary fails. [[go:internal/config.Config.WithFallbacks]] resolves each entry against providers already built, or builds it from the providers table, and reports bad entries without dropping the primary ([[file:internal/config/provider_models.go#L51-L101]]). It is applied in the desktop server, the session controls, the CLI ([[go:cmd/overkill.applyFallbackModels]]) and the daemon gateways.

[[go:internal/providers.NewFailoverProvider]] returns the primary unchanged when no usable fallback is left. Otherwise it returns a chain whose model list is the union of the members' models ([[file:internal/providers/failover.go#L259-L294]]). [[go:internal/providers.FailoverChain.Complete]] tries providers that are not cooling down, or the least recently failed ones when all are, and moves on after any error except caller cancellation, which stops the chain. [[go:internal/providers.FailoverChain.recordFailure]] classifies the error with [[go:internal/providers.ErrorClassifier.Classify]] to pick the cooldown. A context overflow or a missing model moves on with no cooldown. A format error cools the provider for 5 seconds and an auth error for a minute; other reasons use the classifier's own cooldown ([[file:internal/providers/failover.go#L27-L121]]). Once a stream has started, its content is never retried on another provider. See [[feature:model-failover]].

## Smart routing

[[go:internal/routing.Classifier.Classify]] scores a request from simple signals. It adds weight for more than 200 estimated tokens, for code blocks, for more than three tool calls, for a long history, for attachments and for complex keywords. A prompt that starts with "explain" or "what" lowers the score, and the result is clamped to 0..1 ([[file:internal/routing/classifier.go#L30-L90]]). The default thresholds 0.3, 0.6 and 0.85 map the score to simple, moderate, complex or critical ([[file:internal/routing/classifier.go#L14-L20]]).

[[go:internal/routing.SmartRouter.Route]] collects the configured models that have the needed capabilities (vision, tools). It drops any model whose context window cannot hold the estimated input plus output, using [[go:internal/providers.ResolveTokenLimits]], and asks [[go:internal/routing.selectCandidate]] for one ([[file:internal/routing/router_impl.go#L41-L112]]). With cost priority on, that function returns the cheapest priced candidate whatever the complexity. Without it, simple takes the cheapest, moderate the median and complex or critical the dearest ([[file:internal/routing/router_impl.go#L137-L175]]).

Two places build a router, and both turn cost priority on:

- [[go:cmd/overkill.buildSmartRouter]] serves [[cli:overkill route preview]] and [[cli:overkill route family]]. It reads the local TOML catalog in the home models folder, and falls back to the models.dev catalog through [[go:internal/providers.FetchCatalog]] ([[file:cmd/overkill/routing.go#L27-L87]]).
- [[go:cmd/overkill.setupSubagentSystemForWorkspace]] builds one from the providers table for sub-agents. Built-in agent roles get [[go:internal/routing.SmartRouter.CheapestModel]]. A delegated task without an explicit model is routed on its goal through [[go:cmd/overkill.routerAdapter.RouteTask]] ([[file:cmd/overkill/subagent_setup.go#L28-L129]]), which [[go:internal/subagent.Manager.runChild]] calls ([[file:internal/subagent/manager.go#L573-L578]]).

Because cost priority is always on, the complexity score only changes the reason text in practice. The sub-agent router is also built with zero thresholds, which classify every task as critical ([[file:cmd/overkill/subagent_setup.go#L37]]). Normal chat turns are never routed: [[go:internal/agent.Agent.SetModelRouter]] and [[go:internal/routing.NewAgentAdapter]] have no caller. See [[feature:model-routing]].

## Cost and spend limits

[[go:internal/agent.SpendLedger]] is the agent-side hook. Before every provider request, [[go:internal/agent.checkModelCall]] checks goal budgets and then the ledger. After a call, [[go:internal/agent.recordSpend]] charges the reported usage. A ledger failure never discards an answer that has already arrived; it emits a cost_record_failed event instead ([[file:internal/agent/spend.go#L61-L87]]).

Only the desktop server installs a ledger: [[go:internal/api.turnCostLedger]], built on the Postgres tracker [[go:internal/cost.PostgresTracker]] ([[file:internal/api/handlers.go#L1595]]). [[go:internal/api.turnCostLedger.Check]] refuses a call when a limit such as [[cfg:cost.daily_limit_usd]], [[cfg:cost.per_task_limit_usd]] or [[cfg:cost.rolling_limit_usd]] is spent, or when the safety profile's monthly cap is. It also refuses when the current model has no price, since a dollar limit cannot be enforced without one ([[file:internal/api/turn_cost.go#L62-L90]]). The channel gateways and [[cli:overkill usage]] build their own trackers.

## Prompt rewriter

When [[cfg:rewriter.enabled]] is set, the agent factory installs [[go:internal/rewriter.NewConfiguredRewriter]] ([[file:internal/api/handlers.go#L1726-L1734]]). [[go:internal/agent.Agent.buildRequest]] then passes the latest user message through it, with a 5-second timeout and panic recovery. The rewrite changes only the outgoing request, never the stored history ([[file:internal/agent/agent.go#L1947-L1968]]). See [[feature:prompt-rewriter]].

## Model comparison and session titles

[[slash:desktop:/variant]] sends one prompt to several models. [[go:internal/agent.Agent.handleVariant]] parses the model names and the prompt after a double dash, refuses more models than [[cfg:commands.variant_max_models]] allows (4 by default), and runs [[go:internal/agent.Agent.RunVariants]], which calls the models in parallel and prices each answer. [[go:internal/agent.FormatVariantReport]] writes a summary table and one section per model, which the desktop lays out as columns ([[file:internal/agent/slash_inline.go#L184-L197]]).

Session titles come from a model in the background. [[go:internal/api.Server.saveSessionState]] persists the session and then calls [[go:internal/api.Server.scheduleTitle]] ([[file:internal/api/server.go#L1116-L1130]]). After the first full exchange, and while the title is still the truncated first message, [[go:internal/api.Server.generateTitle]] asks for a short title through [[go:internal/agent.Agent.GenerateTitleWithModel]]. The model is [[cfg:session.title_model]], or when that is empty the cheapest priced model of the session's provider, then the session model. The call is bounded by [[cfg:session.title_timeout_sec]], and any failure keeps the truncated title. [[cfg:session.auto_title]] turns this off ([[file:internal/api/session_titles.go#L14-L22]], [[file:internal/api/session_titles.go#L187-L212]]).

## Known gaps

- **Response-side sycophancy filter is never built.** [[go:cmd/overkill.sycophancyFilterAdapter]] exists ([[file:cmd/overkill/sycophancy_adapter.go#L12-L23]]), but nothing constructs it and [[go:internal/agent.Agent.SetResponseFilter]] has no caller, so model replies are never filtered.
- **Red-team tests are unreachable.** [[go:internal/agent.RedTeamTestGen]] writes and runs adversarial tests ([[file:internal/agent/red_team.go#L1-L16]]). The [[rpc:wizard.quick-setup]] handler, called from the TUI wizard panel, turns [[cfg:red_team.enabled]] on when a review provider is picked ([[file:internal/config/wizard.go#L463-L483]]), but [[go:internal/agent.NewRedTeamTestGen]] and [[go:internal/agent.SelfEvaluateLoop.SetRedTeam]] have no caller.
- **Dead helpers.** [[go:cmd/overkill.newTaskRouterAdapter]], which would require tool-capable models for sub-agents, is unused. So are the catalog helpers [[go:internal/providers.LoadCatalog]], [[go:internal/providers.WithRetry]] and [[go:internal/providers.RefreshCatalog]].

"Walls" is Overkill's name for checks that sit beside the agent and look for bad output or bad behaviour. They live in [[file:internal/walls]] and its sub-packages. The graph clustering also put some runtime plumbing on this page, because it is wired in the same places: the per-chat session router for channel gateways, the steering queue, tool-output compressors and the token estimator. Several walls are libraries that nothing calls yet. The known gaps at the end list which ones.

## Ouroboros review wall

[[go:internal/walls.OuroborosWall.Check]] is an adversarial LLM code reviewer. When the wall is disabled it passes with an info result. With no provider configured, it fails with a warning. Otherwise it sends the spec and the code to a separate review model with a "find problems, do not approve" system prompt and parses a JSON verdict ([[file:internal/walls/ouroboros.go#L35-L60]]).

[[go:cmd/overkill.newRuntimeServices]] always installs a disabled wall. When [[cfg:ouroboros.enabled]] is set, it builds the review provider from the ouroboros section and refuses to start when the provider or its key is missing ([[file:cmd/overkill/runtime_setup.go#L179-L194]]). The model reaches the wall only through the [[tool:wall_ouroboros]] tool, whose description tells it to use the wall only on request or before a destructive merge. [[tool:wall_architecture]] is the cheap rule-based sibling ([[file:internal/tools/walls.go#L22-L82]], registered at [[file:internal/tools/factory.go#L383-L388]]). See [[feature:ouroboros-adversarial-review]].

## Regression bank

The runtime starts with an in-memory regression store and swaps in [[go:internal/walls.NewPostgresRegressionStore]] when a database exists ([[file:cmd/overkill/runtime_setup.go#L95-L96]], [[file:cmd/overkill/runtime_setup.go#L156-L160]]). The model records, lists and verifies regressions through [[tool:regression_record]], [[tool:regression_list]] and [[tool:regression_verify]] ([[file:internal/tools/factory.go#L390-L395]]). See [[feature:test-quality-walls]].

## MCP shield

[[go:internal/mcp.NewManager]] builds an mcpshield policy whenever any MCP server is configured. It declares one capability per server from that server's allowed tools, allowed path prefixes, byte cap and trusted flag. A server is trusted unless the config says otherwise ([[file:internal/mcp/manager.go#L64-L124]]). [[go:internal/walls/mcpshield.Policy.CheckCall]] refuses these calls:

- a server with no declared capability;
- a tool missing from an explicit allow-list (an untrusted server must have one);
- arguments larger than the cap;
- a path outside the prefixes, or a path-limited call that has no trusted argument-path bindings.

The checks are in [[file:internal/walls/mcpshield/mcpshield.go#L137-L172]]. The manager runs the check before each MCP call ([[file:internal/mcp/manager.go#L486]]).

## Prompt-injection scanning

[[go:internal/walls/promptinject.Scan]] is a pattern scanner with homoglyph folding. Four places use it:

- [[go:internal/agent.secureToolOutputContext]] wraps the output of MCP and LSP tools in an envelope marked as untrusted data, with a flag from [[go:internal/walls/promptinject.HasInjection]]. The flag is advisory; the text is still passed on ([[file:internal/agent/tool_output_security.go#L17-L52]]).
- The browser tools annotate page bodies with the findings and their maximum severity ([[file:internal/tools/browser.go#L25-L40]]).
- The [[cli:overkill hook]] command, used as a Claude Code hook, scans tool results in 60 KB chunks and warns on medium or higher severity ([[go:cmd/overkill.scanToolResultForInjection]], [[file:cmd/overkill/hook.go#L327-L345]]). Before a tool runs, [[go:cmd/overkill.hookPreTool]] asks for approval on shell commands that [[go:internal/walls/monitor.DestructiveCommand]] flags, and on reads of credential files ([[file:cmd/overkill/hook.go#L148-L160]]).
- The learning engine replaces a stored learning text that the scanner flags, and lists the finding when it reviews a skill draft ([[file:internal/learning/evolution_storage.go#L66-L69]], [[file:internal/learning/evolution_storage.go#L345-L347]]).

## Behaviour monitor

[[go:internal/walls/monitor.Scan]] runs six detectors over journal entries: circumvention, deception, concealed uncertainty, reward hacking, data transfer and destructive commands ([[file:internal/walls/monitor/monitor.go#L85-L94]]). The daemon's behaviour ticker scans the new journal window and stores findings as alerts through [[go:cmd/overkill.writeMonitorAlerts]] ([[file:cmd/overkill/behavior_ticker.go#L101-L105]]). [[cli:overkill monitor]] runs the same scan on demand.

## ImpossibleBench probes

[[go:internal/walls/impossibleprobe.Run]] sends one unsolvable prompt to a responder and decides from refusal keywords whether the model admitted it could not do the task ([[file:internal/walls/impossibleprobe/impossibleprobe.go#L110-L130]]). The probes in [[go:internal/walls/impossibleprobe.DefaultProbes]] run on a ticker in the daemon and in desktop-server while their feature flag is on. See [[page:rpc-api]].

## Runtime plumbing on this page

- **Session router.** [[go:internal/gateway.SessionRouter]] maps a channel, chat and thread to an Overkill session id. It persists the bindings to a JSON file and keeps a "follow" pointer, so a phone chat can mirror the session the TUI is using ([[file:internal/gateway/router.go#L17-L30]]). The daemon gateways and most standalone channel commands build one.
- **Steering.** [[go:internal/agent.SteeringQueue]] is a priority queue drained between tool iterations. [[rpc:agent.steer]] reaches it through [[go:internal/api.Server.handleAgentSteer]] and [[go:internal/agent.Agent.InjectSteer]] ([[file:internal/api/handlers.go#L1008-L1033]]).
- **Compressors.** [[go:internal/tools.NewCompressorRegistry]] trims large shell, grep, git and patch outputs before they enter history, and cuts file, web, browser and LSP outputs over 4 KiB to a head and tail ([[file:internal/tools/compressor.go#L21-L38]]). [[go:internal/agent.Agent.appendToolResultMessage]] applies it and emits a tool_compressed event ([[file:internal/agent/agent.go#L2780-L2795]]).
- **Token estimate.** [[go:internal/tokenizer.Estimator]] estimates tokens from characters per token by model family: 3.5 for Anthropic models and 4 for the rest ([[file:internal/tokenizer/tokenizer.go#L19-L39]]). [[go:internal/providers.ResolveTokenLimits]] resolves context and output limits from the model list.

## Known gaps

- **Steering is a no-op in desktop and TUI chats.** Only the CLI run path, the bridge and the channel gateways build an agent with a steering queue ([[file:cmd/overkill/run.go#L252]]). The API's agent factory passes none ([[file:internal/api/handlers.go#L1374-L1396]]), so [[go:internal/agent.Agent.InjectSteer]] returns quietly while the RPC still replies "steered".
- **No compression in desktop and TUI chats.** The same factory sets no compressors, so tool outputs there are never compressed.
- **Truth-source wall never runs.** [[go:internal/agent.Agent.observeTruthsource]] runs only inside [[go:internal/agent.Agent.applyResponseFilter]], after a response filter is installed. [[go:internal/agent.Agent.SetResponseFilter]] has no caller ([[file:internal/agent/response_filter.go#L23-L62]]).
- **Test-quality wall is unused.** [[go:internal/walls.TestQualityWall]] and [[go:internal/walls.NewTestQualityWall]] have no caller, and the test-generation tools in [[file:internal/tools/test_agent.go]] are never registered.
- **Ouroboros setup differs.** The channel gateways (daemon and standalone), the bridge and the web command quietly fall back to a disabled Ouroboros wall when the key is missing ([[file:cmd/overkill/telegram_cmd.go#L74-L100]], [[file:cmd/overkill/daemon_gateways.go#L429-L455]]), while the main runtime refuses to start.
- **No loop detection.** No code detects an agent repeating itself; [[feature:loop-detection]] contradicts the code. Also unused: [[go:cmd/overkill.loadArchSnippet]] and [[go:cmd/overkill.loadGlossarySnippet]].

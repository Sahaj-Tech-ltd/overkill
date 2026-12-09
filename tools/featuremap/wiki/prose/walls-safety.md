"Walls" is Overkill's name for checks that sit beside the agent and look for bad output or bad behaviour. They live in [[file:internal/walls]] and its sub-packages. The graph clustering also put some runtime plumbing on this page, because it is wired in the same places: the per-chat session router for channel gateways, the steering queue, tool-output compressors and the token estimator. Several walls are libraries that nothing calls yet. The known gaps at the end list which ones.

## Ouroboros review wall

[[go:internal/walls.OuroborosWall.Check]] is an adversarial LLM code reviewer. When the wall is disabled it passes with an info result. With no provider configured, it fails with a warning. Otherwise it sends the spec and the code to a separate review model with a "find problems, do not approve" system prompt and parses a JSON verdict ([[file:internal/walls/ouroboros.go#L35-L60]]).

[[go:cmd/overkill.newRuntimeServices]] always installs a disabled wall. When [[cfg:ouroboros.enabled]] is set, it builds the review provider from the ouroboros section and refuses to start when the provider or its key is missing ([[file:cmd/overkill/runtime_setup.go#L174-L189]]). The model reaches the wall only through the [[tool:wall_ouroboros]] tool, whose description tells it to use the wall only on request or before a destructive merge. [[tool:wall_architecture]] is the cheap rule-based sibling ([[file:internal/tools/walls.go#L22-L82]], registered at [[file:internal/tools/factory.go#L407-L412]]). See [[feature:ouroboros-adversarial-review]].

## Regression bank

The runtime starts with an in-memory regression store and swaps in [[go:internal/walls.NewPostgresRegressionStore]] when a database exists ([[file:cmd/overkill/runtime_setup.go#L100-L101]], [[file:cmd/overkill/runtime_setup.go#L161-L165]]). The model records, lists and verifies regressions through [[tool:regression_record]], [[tool:regression_list]] and [[tool:regression_verify]] ([[file:internal/tools/factory.go#L414-L419]]). See [[feature:test-quality-walls]].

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

## Deploy-hours wall

[[go:internal/walls/deployhours.Gate]] is a time-of-day gate for risky actions. During a risky window, deploy commands, pushes to protected branches, force pushes and edits to auth, migration and deploy-config files need an explicit approval. With [[cfg:deploy_hours.action]] set to block they are refused ([[file:internal/walls/deployhours/deployhours.go#L1-L9]]). The shipped config is on and asks late at night (22:00 to 06:00) and on Friday from 16:00, in the computer's local time zone ([[go:internal/config.DefaultDeployHours]]).

The agent asks at every autonomy level while a window is open ([[file:internal/agent/safety_policy.go#L127-L131]]). A block is refused before the safety profile is checked ([[file:internal/agent/safety_policy.go#L174-L177]]). Each active decision emits a deploy_hours event and writes an alert ([[go:internal/agent.Agent.noteDeployHours]]).

## Loop detector

[[go:internal/agent.Agent.observeLoops]] looks at the current turn's recent tool calls. It flags the same call with the same arguments and the same result, or the same failure from one tool whatever the arguments ([[file:internal/agent/loop_detect.go#L230-L246]]). The defaults are three repeats within the last 20 calls ([[go:internal/config.DefaultLoopDetection]]). With [[cfg:loop_detection.action]] set to steer, [[go:internal/agent.Agent.handleLoops]] adds a system note telling the model to change its approach. After [[cfg:loop_detection.stop_after_steers]] notes, or at once with stop, it ends the turn. Both emit a loop_detected event and write an alert ([[file:internal/agent/loop_detect.go#L268-L293]]). The batch loop and the streaming loop both call it ([[file:internal/agent/react.go#L324]], [[file:internal/agent/stream.go#L861]]).

Both walls are installed on every agent: desktop-server sessions through [[go:internal/api.Server.wireSafetyWalls]], and the CLI run path, chat gateways, bridge, web command and orchestration children through [[go:cmd/overkill.wireSafetyWalls]]. The server refuses a session when the deploy-hours config is invalid. The CLI paths log the error and run without that wall ([[file:internal/api/safety_walls.go#L49-L60]], [[file:cmd/overkill/sandbox_setup.go#L46-L62]]).

## Test-quality wall

[[go:internal/walls.TestQualityWall]] reads a Go test file and its implementation and reports weak tests: no test functions, no edge or error cases. It reads source only and never runs tests or measures coverage. [[cfg:test_quality.enabled]] is on by default ([[file:internal/config/config.go#L200-L219]]). When a session is bound, [[go:cmd/overkill.runtimeServices.bindSession]] passes it to the post-write verifier ([[file:cmd/overkill/runtime_setup.go#L228-L230]]), and [[go:cmd/overkill.verifierAdapter.testQualityResults]] runs it on each written test file. Only failed checks reach the model, in the verifier's tool message ([[file:cmd/overkill/verifier_adapter.go#L197-L238]]).

## Runtime plumbing on this page

- **Session router.** [[go:internal/gateway.SessionRouter]] maps a channel, chat and thread to an Overkill session id. It persists the bindings to a JSON file and keeps a "follow" pointer, so a phone chat can mirror the session the TUI is using ([[file:internal/gateway/router.go#L17-L30]]). The daemon gateways and most standalone channel commands build one.
- **Steering.** [[go:internal/agent.SteeringQueue]] is a priority queue drained between tool iterations. [[rpc:agent.steer]] reaches it through [[go:internal/api.Server.handleAgentSteer]] and [[go:internal/agent.Agent.InjectSteer]] ([[file:internal/api/handlers.go#L1098-L1123]]).
- **Compressors.** [[go:internal/tools.NewCompressorRegistry]] trims large shell, grep, git and patch outputs before they enter history, and cuts file, web, PTY shell, browser and LSP outputs of 8 KiB or more to a 4 KiB head and a 2 KiB tail ([[file:internal/tools/compressor.go#L21-L38]], [[file:internal/tools/compressor_extras.go#L17]]). [[go:internal/agent.Agent.appendToolResultMessage]] applies it and emits a tool_compressed event ([[file:internal/agent/agent.go#L2897-L2912]]).
- **Token estimate.** [[go:internal/tokenizer.Estimator]] estimates tokens from characters per token by model family: 3.5 for Anthropic models and 4 for the rest ([[file:internal/tokenizer/tokenizer.go#L19-L39]]). [[go:internal/providers.ResolveTokenLimits]] resolves context and output limits from the model list.

## Known gaps

- **Steering is a no-op in desktop and TUI chats.** Only the CLI run path, the bridge and the channel gateways build an agent with a steering queue ([[file:cmd/overkill/run.go#L252]]). The API's agent factory passes none ([[file:internal/api/handlers.go#L1477-L1501]]), so [[go:internal/agent.Agent.InjectSteer]] returns quietly while the RPC still replies "steered".
- **No compression in desktop and TUI chats.** The same factory sets no compressors, so tool outputs there are never compressed.
- **Truth-source wall never runs.** [[go:internal/agent.Agent.observeTruthsource]] runs only inside [[go:internal/agent.Agent.applyResponseFilter]], after a response filter is installed. [[go:internal/agent.Agent.SetResponseFilter]] has no caller ([[file:internal/agent/response_filter.go#L23-L62]]).
- **Test-generation tools are unused.** The test_generate and test_validate tools in [[file:internal/tools/test_agent.go]] are never registered.
- **Ouroboros setup differs.** The channel gateways (daemon and standalone), the bridge and the web command quietly fall back to a disabled Ouroboros wall when the key is missing ([[file:cmd/overkill/telegram_cmd.go#L77-L103]], [[file:cmd/overkill/daemon_gateways.go#L433-L459]]), while the main runtime refuses to start.
- **Unused snippet loaders.** [[go:cmd/overkill.loadArchSnippet]] and [[go:cmd/overkill.loadGlossarySnippet]].

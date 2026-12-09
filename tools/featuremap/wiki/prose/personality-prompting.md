## What this subsystem is

Two small packages shape the words around the model's work.

- `internal/personality` decides tone. It holds the personality levels, the soul.md file, the per-turn detectors (frustration, working style, blind spots, cold start), the Memo thinking-phrase engine, fun facts and movie quotes, and the model fingerprint used to recalibrate after a model change.
- `internal/prompt` (with `internal/prompt/chips`) adds short context lines such as the directory, git branch and git diff to each turn.

None of this calls the model itself. Everything ends up either as text appended to the system prompt by [[go:internal/agent.Agent.buildRequest]] (see [[page:agent-loop]]) or as data returned to the desktop and TUI over RPC.

## Personality levels and the base prompt

[[cfg:personality.level]] holds one of off, subtle, witty or full. [[go:internal/personality.ParseLevel]] maps unknown values to off ([[file:internal/personality/prompt.go#L11-L22]]). [[go:internal/personality.PromptStyle]] turns the level into one "Communication style" paragraph and a rule that style never overrides accuracy, security or approval. It adds a language line only when [[cfg:personality.language]] looks like a real locale tag and is not `en` ([[file:internal/personality/prompt.go#L28-L48]]). [[go:internal/personality.WithPromptStyle]] appends that to the base prompt. It is applied in three places:

- the API session agent, in [[go:internal/api.Server.createAgent]] ([[file:internal/api/handlers.go#L1421]]);
- the CLI, in [[go:cmd/overkill.buildSystemPrompt]] ([[file:cmd/overkill/run.go#L1123]]);
- delegated child runs, in [[go:internal/childruntime.runner.Run]] ([[file:internal/childruntime/runtime.go#L159]]).

## soul.md

[[go:internal/personality.SoulPath]] places soul.md in the memories folder of the Overkill home ([[file:internal/personality/soul.go#L56-L61]]). API session agents and `overkill run` register it with [[go:internal/agent.Agent.SetSoulFile]] unless the level is off ([[file:internal/api/handlers.go#L1563-L1568]], [[file:cmd/overkill/run.go#L380-L384]]). Delegated child runs do not. Every request then re-reads it through [[go:internal/agent.Agent.soulSection]] and [[go:internal/personality.LoadSoulPrompt]], so edits apply on the next turn. [[go:internal/personality.SoulPrompt]] frames the content as "## Soul", says it cannot authorize tools, and truncates it at 64 KB on a UTF-8 boundary ([[file:internal/personality/soul.go#L66-L81]]). The desktop edits the file from the memory tabs (the "Save soul.md" button). See [[feature:memory-personality-soul]].

## Per-turn directives

The agent asks a personality provider for an extra block every turn ([[go:internal/agent.Agent.personalitySection]]). There are two providers.

**API sessions (desktop, TUI, gateways).** [[go:internal/api.Server.attachExclusives]] installs [[go:internal/api.funRuntime.directives]] as the provider and registers an after-turn hook for the behaviour and intent drift checks ([[file:internal/api/fun_rpc.go#L389-L422]]; see [[page:learning-journal]]). Chat entry points feed each message to [[go:internal/api.Server.observeTurnInput]], which calls [[go:internal/api.funRuntime.observe]] ([[file:internal/api/fun_rpc.go#L230-L281]]). That function:

1. skips empty input, slash commands and a duplicate of the same input within 2 seconds;
2. returns early when the level is off;
3. feeds [[go:internal/personality.StyleInferencer.Observe]], [[go:internal/personality.BlindSpotDetector.Observe]] and [[go:internal/personality.FrustrationDetector.Observe]];
4. builds one-off directives: the cooking-mode opening line when [[go:internal/personality.CookingMode.Triggered]] fires ([[feature:cooking-mode]]), a blind-spot heads-up, and a first-session question when [[go:internal/personality.ColdStartManager.IsColdStart]] is true;
5. records relationship beats for late-night sessions and the first frustration signal.

[[go:internal/api.funRuntime.directives]] then joins those directives. It adds a "user seems frustrated" line while the detector is hot ([[feature:frustration-detection]]) and one line for the inferred communication style ([[feature:relationship-engine]]). Last come [[go:internal/api.promptFlagSections]]: every feature flag with a `prompt` tag that is enabled for the session adds its text, so a rollout percentage becomes a per-session prompt split test ([[file:internal/api/fun_rpc.go#L284-L332]]).

**CLI (`overkill run`).** When the level is not off, [[go:cmd/overkill.runAgent]] builds its own detectors and its own provider, which emits blind-spot, transparency, frustration and communication-style lines. It also prints the cold-start opening question on a first session ([[file:cmd/overkill/run.go#L380-L474]]). At level off none of this is installed.

## Recalibration after a model change

[[go:cmd/overkill.applyRecalibrationProbe]] runs for every session agent through [[go:cmd/overkill.sessionAgentConfigurator]]. It compares the current model with the fingerprint saved as model_fingerprint.json in the memories folder, using [[go:internal/personality.FingerprintTracker.BootCheck]] and saves the new fingerprint. When the model family changed, it adds the previous model's failed-hypothesis areas and installs the result as a boot notice for the first few turns ([[file:cmd/overkill/agent_wiring.go#L189-L218]]). See [[feature:model-fingerprint]].

## Context chips

[[go:internal/api.Server.createAgent]] builds a [[go:internal/prompt.ChipManager]] with [[go:internal/prompt/chips.NewDirectoryChip]], [[go:internal/prompt/chips.NewGitBranchChip]] and [[go:internal/prompt/chips.NewGitDiffChip]] for the session folder, and passes it to [[go:internal/agent.Agent.SetChipManager]] ([[file:internal/api/handlers.go#L1606-L1610]]). That installs [[go:internal/prompt.ChipManager.ContextProvider]] as the agent's context provider. [[go:internal/prompt.ChipManager.Render]] writes one "[Title]: value" line per enabled chip and silently drops chips that fail or return nothing ([[file:internal/prompt/manager.go#L67-L116]]). The git diff chip runs `git diff --stat HEAD` with a 5-second timeout on every turn ([[file:internal/prompt/chips/git_diff.go#L38-L57]]). The agent gives the provider a 5-second budget, caps its output at 4000 characters and passes it through the injection scanners ([[file:internal/agent/agent.go#L2030-L2041]]). CLI agents get no chips. See [[feature:context-chips]].

## Memo, fun facts and quotes in the UI

[[go:internal/personality.MemoEngine]] matches the user's message or the current tool against phrase rules, and custom rules persist in the database. [[rpc:memo.phrase]] and [[rpc:memo.learn]] expose it ([[go:internal/api.Server.handleMemoPhrase]]). On the desktop, [[js:desktop/src/chat-controls.cjs#createChatCalls.memo]] calls [[rpc:memo.phrase]], and [[js:desktop/src/harness-core.js#createMemo]] rotates the thinking line. [[js:desktop/src/harness-core.js#flourishes]] hides Memo, facts and the boot line at level off, and shows quotes every second finished turn at witty and every turn at full. [[rpc:fun.fact]] and [[rpc:fun.quote]] back the [[ui:desktop#fun-fact-next]] and [[ui:desktop#fun-quote-next]] buttons, and [[rpc:personality.status]] reports the level ([[go:internal/api.Server.handleFunRPC]]).

## Known gaps

- **The Personality struct is dead code.** [[go:internal/personality.New]] and [[go:internal/personality.Personality.InjectPersonality]] (identity block, witty and full overlays, the "acknowledge once" pattern) have no production caller. The embedded identity from [[go:internal/personality.LoadIdentity]] is loaded only by that constructor, so it never reaches a prompt.
- **The TUI banner ignores the backend.** It uses the local synchronous [[js:tui/src/components/memo-phrases.ts#matchMemoPhrase]] ([[file:tui/src/components/memo-banner.tsx#L123-L126]]). [[js:tui/src/components/memo-phrases.ts#matchMemoPhraseAsync]] and [[js:tui/src/components/memo-phrases.ts#memoLearnAsync]] are never called, so the TUI never uses [[rpc:memo.phrase]] or [[rpc:memo.learn]], even though [[js:tui/src/components/memo-phrases.ts#setMemoClient]] is set.
- **The CLI transparency warnings never fire.** The CLI builds a [[go:internal/personality.TransparencyEngine]] but nothing calls [[go:internal/personality.TransparencyEngine.RecordFailure]] or [[go:internal/personality.TransparencyEngine.LoadFromJournal]], so its warning is always empty.
- **The API detectors are shared by all sessions.** The server keeps one [[go:internal/api.funRuntime]], with one style inferencer, blind-spot detector and frustration detector ([[file:internal/api/fun_rpc.go#L105-L128]], [[file:internal/api/fun_rpc.go#L67-L79]]). Only the one-off directives are stored per session, so frustration in one session adds the "user seems frustrated" line to every session for five minutes.
- **Fun facts have no sources.** [[go:internal/personality.FunFact]] has no source field ([[feature:fun-facts]] is claim-partial).

## What this subsystem is

A skill is a Markdown playbook (a SKILL.md, or a single .md file) with front matter: name, description, category, tags, triggers and optional conditions. The agent does not call skills like tools. Each turn, the enabled skills that apply are pasted into the system prompt as reference text. The pieces are:

- `internal/skills`: parsing, the registry, condition matching and the extractor;
- `internal/skills/safety`: hash scanning through VirusTotal;
- `internal/skills/registry`: the ClawHub store client;
- [[go:cmd/overkill.skillCmd]]: the [[cli:overkill skill]] commands;
- two RPCs and the [[tool:skill_extract]] tool.

`internal/settings`, a small reflection-based settings registry, shares this page because the graph clusters it here.

## Where skills come from

1. **Bundled.** bundled_skills.go embeds the repo's skills folder into the binary as [[go:github.com/Sahaj-Tech-ltd/overkill.SkillsFS]]. On every boot, [[go:cmd/overkill.BootstrapOverkillHome]] copies each bundled skill folder that the home skills folder does not have yet, and never overwrites one that exists ([[file:cmd/overkill/bootstrap.go#L151-L156]], [[file:cmd/overkill/bootstrap.go#L197-L240]]). Once copied, they load as user skills.
2. **Loaded at boot.** The root command's pre-run hook builds a persistent registry with [[go:internal/skills.NewPersistentRegistry]], which keeps each skill's enabled state in skill-state. It then loads every file through [[go:internal/skills.Loader.LoadAll]] and registers each one ([[file:cmd/overkill/root.go#L150-L166]]). A skill is enabled only when its front matter says `enabled: true` or a saved toggle in skill-state says so ([[file:internal/skills/loader.go#L504]], [[file:internal/skills/registry.go#L47-L50]]). Six of the 13 bundled skills set it. The bundled folder comes from the OVERKILL_BUNDLED_SKILLS variable, and user skills come from the home skills folder.
3. **Installed from ClawHub.** [[cli:overkill skill search]] and [[cli:overkill skill install]] use [[go:internal/skills/registry.Client]], whose default store is clawhub.com. [[go:internal/skills/registry.Client.Install]] refuses to run without a scanner. It unpacks the download into a temp folder, scans it, and only then renames it into place, keeping the old copy until the rename succeeds ([[file:internal/skills/registry/registry.go#L145-L204]]).
4. **Written by the agent.** [[tool:skill_extract]] ([[go:internal/tools.SkillExtractTool.Execute]]) calls [[go:internal/skills.Extract]] to render a SKILL.md from a name, triggers and an optional transcript. The session runtime points it at the home skills folder ([[file:cmd/overkill/runtime_setup.go#L102]]). See [[feature:self-writing-skills]].

## Safety scanning

[[go:cmd/overkill.defaultScanner]] uses [[go:internal/skills/safety.VirusTotalScanner]] when OVERKILL_VT_API_KEY is set, and [[go:internal/skills/safety.NoopScanner]] otherwise ([[file:cmd/overkill/skill_cmd.go#L32-L39]]). [[go:internal/skills.Loader.filterUnsafe]] drops user skills whose folder scans as malicious or suspicious and records them for [[cli:overkill skill block-list]]. Scan errors do not block a skill ([[file:internal/skills/loader.go#L140-L171]]). Skills in the OVERKILL_BUNDLED_SKILLS folder are never scanned. Without a key, every file scans as clean ([[file:internal/skills/safety/safety.go#L89-L91]]), so ClawHub installs are not checked either.

## How skills reach the prompt

[[go:internal/agent.Agent.buildRequest]] calls [[go:internal/agent.Agent.renderSkillSection]] with the latest user message ([[file:internal/agent/agent.go#L1981]]). That function ([[file:internal/agent/skills_prompt.go#L54-L131]]):

1. builds a [[go:internal/skills.MatchContext]] from the time, the current folder, the folder's language from [[go:internal/skills.DetectRepoLanguage]], and the last tool output;
2. adds every enabled skill with no triggers whose conditions match (always-on skills);
3. adds enabled skills whose triggers match the message through [[go:internal/skills.Registry.MatchWithContext]];
4. removes duplicate names, then wraps each skill in numbered delimiters. A header says skills are context, not commands, and cannot override identity, security or the user's request. Names and bodies are sanitized so a skill cannot break out of its frame.

Each agent gets the registry through [[go:internal/agent.Agent.SetSkillRegistry]]:

- API sessions, in [[go:internal/api.Server.createAgent]] ([[file:internal/api/handlers.go#L1547]]);
- the CLI ([[file:cmd/overkill/run.go#L304]]);
- delegated children ([[file:internal/childruntime/runtime.go#L164]]).

All three share the process-wide registry loaded at boot. Read-only audit children get no registry ([[file:cmd/overkill/audit_setup.go#L22]]).

## UI and RPC

[[rpc:skills.list]] and [[rpc:skills.toggle]] are served by [[go:internal/api.Server.handleSkillsList]] and [[go:internal/api.Server.handleSkillsToggle]]. Toggling calls [[go:internal/skills.Registry.UpdateEnabled]] on the same registry the agents read, so the change applies on the next turn and is saved ([[file:internal/api/skills_handlers.go#L46-L73]]). The TUI skills sidebar is the client of both RPCs: [[js:tui/src/components/sidebar/panel-models.ts#SkillsPanelModel.reload]] and [[js:tui/src/components/sidebar/panel-models.ts#SkillsPanelModel.setEnabled]].

The desktop store tab uses the CLI rather than RPC. [[preload:overkill.cli.skillSearch]], [[preload:overkill.cli.skillInstall]] and [[preload:overkill.cli.skillList]] run `skill search`, `skill install` and `skill list` on the bundled binary ([[file:desktop/src/main.cjs#L393-L395]]). [[ui:desktop#team-skill-auto]] toggles automatic skill drafts for hub sessions through [[preload:overkill.hub.setAutoSkills]]. See [[feature:skills-manager]].

## Settings registry

[[go:internal/settings.Register]] records a pointer to a struct under a group key. [[go:internal/settings.LoadAll]] reads settings.toml from the home folder, applies the `default` struct tags, merges the file's section for each group, and validates `min`/`max` bounds ([[file:internal/settings/settings.go#L89-L160]]). The root hook calls it on every boot. [[cli:overkill settings]] prints the groups. The agent registers one group, [[go:internal/agent.AgentSettings]] ([[file:internal/agent/settings.go#L8-L18]]).

## Known gaps

- **New skills need a restart.** Skills are loaded only at process start. Hot reload publishes skill-folder changes on a skill subject, but nothing subscribes to it: [[go:internal/hotreload.WireAgent]] listens only to config. [[go:internal/skills.Loader.Watch]] has no caller. So a skill written by [[tool:skill_extract]] or installed through the desktop does not appear in a running backend.
- **One invalid skill stops every command.** A skill that fails validation or parsing makes [[go:internal/skills.Loader.LoadAll]] return an error, and the root hook returns it ([[file:cmd/overkill/root.go#L157-L160]]). [[tool:skill_extract]] can write such a file: description is optional in its schema, but [[go:internal/skills.Validate]] requires one, and names may be up to 60 characters against a limit of 50 ([[file:internal/skills/extractor.go#L68-L74]], [[file:internal/skills/validate.go#L16-L30]]).
- **Extracted skills start disabled.** [[go:internal/skills.Extract]] writes no `enabled` field, so even after a restart the new skill stays off until someone toggles it.
- **Boot loads skills without the safety scan.** The root hook's loader has no scanner ([[file:cmd/overkill/root.go#L157]]), so [[go:internal/skills.Loader.filterUnsafe]] runs only for [[cli:overkill skill list]] and [[cli:overkill skill block-list]]. Skills those commands report as blocked are still active in agent sessions.
- **Conditions check the wrong folder.** They use the process's current folder, not the session folder. The desktop backend is started with the Overkill home as its working folder ([[file:desktop/src/backend.cjs#L86]]), so folder-glob and language conditions do not see the user's project there.
- **Settings are read but never applied.** No code passes [[go:internal/agent.AgentSettings]] to the agent ([[feature:runtime-settings-registry]] is claim-partial). The file is also decoded with go-toml, which matches field names and `toml` tags but not the `setting` tag, so a key like max_tool_output_chars in settings.toml is ignored ([[file:internal/settings/settings.go#L141-L149]]).
- **Recurrence counting depends on the model.** It happens only when the model calls [[tool:learn_record]], because [[go:internal/agent.Agent.SetLearningRecorder]] has no production caller. The trigger behind that tool is built with no callback, so the save-as-skill suggestion only appears in the tool result ([[file:cmd/overkill/runtime_setup.go#L310]]).

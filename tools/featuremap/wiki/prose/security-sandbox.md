This page covers the checks that stand between the model and the host: the scanners that block dangerous commands and prompt injection, the privilege gate, the completion auditor, post-write verification and the hallucination scanner. The short version: the scanners and the bash validators run on every top-level agent, chat sessions ask before lifting a block and record each decision, and shell commands can run in an optional Docker sandbox.

## The scanner interface

Every scanner implements [[go:internal/security.Scanner]]: Scan takes a string and returns a [[go:internal/security.ScanResult]] with findings, a maximum [[go:internal/security.ThreatLevel]] and a blocked flag ([[file:internal/security/security.go#L30-L57]]). The agent receives its list in agent.Config. The API server's per-session agent gets a command scanner and an injection scanner built from the security config ([[file:internal/api/handlers.go#L1491-L1500]]). [[file:cmd/overkill/run.go#L241-L250]], [[cli:overkill web]] and the chat gateways (Slack, Telegram, Discord, Matrix and others) build the same pair. Sub-agent children are built without scanners ([[file:internal/childruntime/runtime.go#L160]]), but their tool list is limited to file, patch and audit tools, with no shell ([[file:internal/childruntime/runtime.go#L133-L151]]).

The agent uses the list in three places:

1. [[go:internal/agent.Agent.runAdmitted]] scans the user's message before the turn starts. If any scanner reports it blocked, the run returns with the first finding as the reason ([[file:internal/agent/agent.go#L1462-L1474]]).
2. [[go:internal/agent.Agent.preToolScan]] runs before a tool executes. It first checks protected paths ([[go:internal/agent.checkProtectedPaths]]) and the session safety policy. Then it pulls the command out of shell-like tool calls with [[go:internal/agent.extractScanPayload]] and runs every scanner on it ([[file:internal/agent/tool_scan.go#L22-L69]]).
3. Context injected into the prompt is cleaned by [[go:internal/agent.scanInjection]] ([[file:internal/agent/agent.go#L2040]]).

## Command scanner

[[go:internal/security.NewCommandScanner]] starts with built-in deny patterns, such as recursive deletes of the root or home folder and fork bombs ([[file:internal/security/scanner.go#L146-L162]]). Options add more. [[go:internal/security.WithExtraDenyPatterns]] and [[go:internal/security.WithForbiddenPaths]] read [[cfg:security.deny_patterns]] and [[cfg:security.forbidden_paths]], and [[go:internal/security.WithMaxCommandLen]] reads [[cfg:security.max_command_len]].

[[go:internal/security.CommandScanner.Scan]] does the following ([[file:internal/security/scanner.go#L235-L375]]):

- refuses inputs over the length cap;
- matches every deny pattern;
- parses the input as shell with [[go:internal/security.ShellSyntaxFindings]], so flag order and quoting tricks are seen through;
- decodes base64 and hex runs and scans them again with [[go:internal/security.CommandScanner.decodeAndScan]];
- applies a rate limit through [[go:internal/security.CommandScanner.checkAndRecord]].

Anything at high level or above blocks the command, and so does going over the rate limit. A block can be lifted only when a [[go:internal/security.PermissionManager]] is attached and holds a grant for every pattern that fired. Encoded and unnamed hazards can never be lifted. Feature: [[feature:command-scanner]].

The shell tools also scan on their own as a second layer. The PTY tool builds a scanner in [[go:internal/tools.NewPTYShellTool]] and runs it inside Execute ([[file:internal/tools/pty_shell.go#L116-L128]]). That scanner has only the built-in patterns: it gets the project path but not the configured deny patterns, forbidden paths or length cap ([[file:internal/tools/pty_shell.go#L59-L68]]).

## Injection and secret scanners

[[go:internal/security.InjectionScanner.Scan]] normalizes the text first. It applies NFKD, strips invisible characters with [[go:internal/security.stripInvisible]] and maps look-alike letters with [[go:internal/security.mapHomoglyphs]]. Then it matches its patterns, redacts the matches and decodes base64 runs to scan them again ([[file:internal/security/injection.go#L102-L140]]). The redaction offsets come from the normalized text but are cut out of the original, so they can land in the wrong place when normalization changes the text's length ([[file:internal/security/injection.go#L154-L159]]). [[feature:injection-scanner]] is marked claim "partial": the claim says 35 or more patterns and URL decoding, but the scanner has 11 patterns and no URL-decoding pass.

[[go:internal/security.SecretScanner]] matches credential shapes. It is used to keep files with secrets out of the sequential-item prompt ([[file:internal/agent/sequential_context.go#L183]]) and to keep secrets out of learning drafts ([[file:internal/learning/evolution_storage.go#L25]]). The git push preview that would scan diffs, [[go:internal/tools.GeneratePushPreview]] and [[go:internal/tools.ScanForSecrets]], has no caller, so [[feature:secret-scanning]] is only partial.

## Bash validator chain

[[file:internal/tools/bash/security.go]] is a chain of validators whose design, by its header comment, follows Claude Code's bash permission checks. Each validator returns allow, deny, ask or passthrough, and the first answer that is not passthrough wins ([[go:internal/tools/bash.ValidateWith]], [[go:internal/tools/bash.AllValidators]]). The tool factory turns it on for both shell tools unless [[cfg:security.bash_validators]] is false ([[file:internal/tools/factory.go#L175]], [[file:internal/tools/factory.go#L185]]). Every entry point that builds tools passes that setting.

The chain is used twice. Inside the shell tool, a deny is refused outright, except for the dangerous commands the approval flow already handles ([[go:internal/tools/bash.Result.Refuses]], [[file:internal/tools/shell.go#L258-L263]]). Before the tool runs, [[go:internal/agent.shellSyntaxNeedsReview]] turns an ask verdict, or one of those dangerous commands, into an approval request when the safety profile confirms dangerous commands ([[file:internal/agent/safety_policy.go#L140-L171]]).

## Privilege gate, permissions and ledger

[[go:internal/security.PrivilegeGate]] has two modes, reader and writer ([[file:internal/security/privilege.go#L19-L23]]). Writer mode allows everything. Reader mode allows only the tools that [[go:internal/security.IsWriteLikeTool]] treats as read-only, which include the five git insight tools ([[file:internal/security/privilege.go#L80-L87]]). [[cli:overkill run]] installs a gate in writer mode ([[file:cmd/overkill/run.go#L335-L336]]).

Desktop and TUI chats get more. [[go:internal/api.Server.wirePermissionSafety]] attaches a ledger, a gate whose starting mode comes from [[cfg:security.privilege_mode]], and, unless [[cfg:security.ask_to_override_blocks]] is false, an escalation prompt ([[file:internal/api/permissions.go#L20-L45]]). The prompt asks through the same dialog as tool approvals, with three choices: allow once, allow for the rest of this chat, and deny ([[go:internal/api.Server.escalationPrompt]]). It is used in two cases:

- **A blocked command.** When the command scanner blocks a call on patterns that a grant can lift, [[go:internal/agent.Agent.escalateScan]] asks. On a yes it records the grant through [[go:internal/security.CommandScanner.Grant]], once or for the project, and scans again ([[file:internal/agent/escalation.go#L89-L124]]). Encoded or over-long commands are never offered.
- **Reader mode.** When the gate refuses a write-like tool, [[go:internal/agent.Agent.escalateReader]] asks. "Allow for the rest of this chat" switches the chat to writer mode ([[file:internal/agent/escalation.go#L126-L142]], [[file:internal/agent/react.go#L475-L478]]).

The auto autonomy level never asks, so a block stays a block there ([[file:internal/agent/escalation.go#L53-L61]]). [[rpc:session.privilege]] reads or sets a loaded chat's mode ([[go:internal/api.Server.handleSessionPrivilege]]).

[[go:internal/security.Ledger]] writes each permission decision as a JSON line in a per-session file ([[go:internal/security.SessionLedgerPath]]). [[go:internal/agent.Agent.recordPermission]] records approvals, escalation answers, and refusals made because nobody could be asked ([[file:internal/agent/agent.go#L2838-L2884]]). Chat sessions, [[cli:overkill run]] and the chat gateways attach one ([[file:cmd/overkill/run.go#L283-L290]]). [[rpc:session.permissions]] returns a chat's recent decisions and its mode, reading the file when the chat is not loaded ([[file:internal/api/permissions.go#L78-L121]]). [[cli:overkill permissions]] prints the same list for a session id, or for "gateways".

## Docker sandbox

When [[cfg:security.sandbox_enabled]] is set, the shell and PTY shell tools run each command in a throwaway Docker container with the session workspace mounted ([[file:internal/tools/shell.go#L316-L324]]). Networking is off by default, and only the environment variables a tool call names reach the container. It is not a VM: the container shares the host kernel, and file edits, git, MCP servers and the browser still run on the host ([[file:internal/sandbox/docker.go#L1-L9]]). The image, network, mount, memory and CPU limits are under [[cfg:security.sandbox]] ([[file:internal/config/safety_walls.go#L197-L227]]).

The sandbox never falls back to the host. A session's tools get theirs from [[go:cmd/overkill.sessionSandbox]], which refuses to start the session when Docker cannot run it ([[file:cmd/overkill/runtime_setup.go#L246]]). The gateways and the web command use [[go:cmd/overkill.commandSandbox]], which logs the problem and builds a sandbox that refuses every command ([[go:internal/sandbox.ForCommand]]). The desktop server also refuses a session whose shell tools were built without the sandbox while the setting is on ([[go:internal/api.Server.requireSandboxedTools]], [[file:internal/api/handlers.go#L1468]]). [[go:internal/security.WithSandbox]], an older scanner option that would add sandbox deny patterns, still has no caller. Feature: [[feature:execution-sandbox]].

## Completion audits, verification and hallucination scan

[[go:internal/audit.Auditor.Audit]] compares a snapshot taken before the work with the workspace now. It runs the build and test checks chosen from the project's manifests, checks each claimed file, and can ask a read-only subagent for a semantic review ([[file:internal/audit/auditor.go#L144-L201]]). [[go:cmd/overkill.newCompletionAuditor]] wires that subagent with a one-child manager. You can reach the auditor through [[slash:core:/audit]], [[cli:overkill audit]] and [[rpc:session.audit]] ([[file:internal/api/audit.go#L43-L55]]). Feature: [[feature:completion-audits]].

[[go:internal/verify.DefaultRegistry]] maps the extensions .go, .toml, .json, .yaml and .yml to verifiers. [[go:internal/verify.VerifyPaths]] runs them on the files a write tool touched. They run from the Claude Code hook in [[go:cmd/overkill.hookPostWrite]], together with the reward-hack check [[go:internal/verify.AuditPaths]], which flags test files written without matching code. They also run in the agent through the verifier adapter, [[go:cmd/overkill.newVerifierAdapter]], which also runs the test-quality wall on [[page:walls-safety]]. Feature: [[feature:post-write-verification]].

[[go:internal/halluscan.Scanner.Scan]] marks backticked identifiers in a reply that appear nowhere in the evidence, at most five per reply. Only [[cli:overkill run]] installs it, unless `OVERKILL_NO_HALLUSCAN` is set ([[file:cmd/overkill/run.go#L340-L343]]). Feature: [[feature:hallucination-scan]].

## Auth

[[file:internal/auth/auth.go]] holds OAuth device-code flows for Anthropic and Copilot, and token files kept under the user's Overkill folder through [[go:internal/security.SafePath]]. In the main code only [[go:internal/auth.LoadToken]] is used, by [[go:internal/providers.ResolveOAuthAPIKey]]. [[go:internal/auth.StartDeviceFlow]] and [[go:internal/auth.PollForToken]] are called only from tests.

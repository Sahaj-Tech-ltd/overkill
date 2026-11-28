This page covers the checks that stand between the model and the host: the scanners that block dangerous commands and prompt injection, the privilege gate, the completion auditor, post-write verification and the hallucination scanner. The short version: the scanners run on every top-level agent; several permission features are only half wired; and there is no execution sandbox.

## The scanner interface

Every scanner implements [[go:internal/security.Scanner]]: Scan takes a string and returns a [[go:internal/security.ScanResult]] with findings, a maximum [[go:internal/security.ThreatLevel]] and a blocked flag ([[file:internal/security/security.go#L30-L48]]). The agent receives its list in agent.Config. The API server's per-session agent gets a command scanner and an injection scanner built from the security config ([[file:internal/api/handlers.go#L1388-L1395]]). [[file:cmd/overkill/run.go#L241-L250]], [[cli:overkill web]] and the chat gateways (Slack, Telegram, Discord, Matrix and others) build the same pair. Sub-agent children are built without scanners ([[file:internal/childruntime/runtime.go#L155]]), but their tool list is limited to file, patch and audit tools, with no shell ([[file:internal/childruntime/runtime.go#L128-L146]]).

The agent uses the list in three places:

1. [[go:internal/agent.Agent.runAdmitted]] scans the user's message before the turn starts. If any scanner reports it blocked, the run returns with the first finding as the reason ([[file:internal/agent/agent.go#L1408-L1420]]).
2. [[go:internal/agent.Agent.preToolScan]] runs before a tool executes. It first checks protected paths ([[go:internal/agent.checkProtectedPaths]]) and the session safety policy. Then it pulls the command out of shell-like tool calls with [[go:internal/agent.extractScanPayload]] and runs every scanner on it ([[file:internal/agent/tool_scan.go#L22-L59]]).
3. Context injected into the prompt is cleaned by [[go:internal/agent.scanInjection]] ([[file:internal/agent/agent.go#L1977]]).

## Command scanner

[[go:internal/security.NewCommandScanner]] starts with built-in deny patterns, such as recursive deletes of the root or home folder and fork bombs ([[file:internal/security/scanner.go#L144-L160]]). Options add more. [[go:internal/security.WithExtraDenyPatterns]] and [[go:internal/security.WithForbiddenPaths]] read [[cfg:security.deny_patterns]] and [[cfg:security.forbidden_paths]], and [[go:internal/security.WithMaxCommandLen]] reads [[cfg:security.max_command_len]].

[[go:internal/security.CommandScanner.Scan]] does the following ([[file:internal/security/scanner.go#L233-L364]]):

- refuses inputs over the length cap;
- matches every deny pattern;
- parses the input as shell with [[go:internal/security.ShellSyntaxFindings]], so flag order and quoting tricks are seen through;
- decodes base64 and hex runs and scans them again with [[go:internal/security.CommandScanner.decodeAndScan]];
- applies a rate limit through [[go:internal/security.CommandScanner.checkAndRecord]].

Anything at high level or above blocks the command, and so does going over the rate limit. A block can be lifted only when a [[go:internal/security.PermissionManager]] is attached and holds a grant for every pattern that fired. Encoded and unnamed hazards can never be lifted. Feature: [[feature:command-scanner]].

The shell tools also scan on their own as a second layer. The PTY tool builds a scanner in [[go:internal/tools.NewPTYShellTool]] and runs it inside Execute ([[file:internal/tools/pty_shell.go#L108-L120]]). That scanner has only the built-in patterns: it gets the project path but not the configured deny patterns, forbidden paths or length cap ([[file:internal/tools/pty_shell.go#L49-L58]]).

## Injection and secret scanners

[[go:internal/security.InjectionScanner.Scan]] normalizes the text first. It applies NFKD, strips invisible characters with [[go:internal/security.stripInvisible]] and maps look-alike letters with [[go:internal/security.mapHomoglyphs]]. Then it matches its patterns, redacts the matches and decodes base64 runs to scan them again ([[file:internal/security/injection.go#L102-L140]]). The redaction offsets come from the normalized text but are cut out of the original, so they can land in the wrong place when normalization changes the text's length ([[file:internal/security/injection.go#L154-L159]]). [[feature:injection-scanner]] is marked claim "partial": the claim says 35 or more patterns and URL decoding, but the scanner has 11 patterns and no URL-decoding pass.

[[go:internal/security.SecretScanner]] matches credential shapes. It is used to keep files with secrets out of the sequential-item prompt ([[file:internal/agent/sequential_context.go#L183]]) and to keep secrets out of learning drafts ([[file:internal/learning/evolution_storage.go#L25]]). The git push preview that would scan diffs, [[go:internal/tools.GeneratePushPreview]] and [[go:internal/tools.ScanForSecrets]], has no caller, so [[feature:secret-scanning]] is only partial.

## Bash validator chain

[[file:internal/tools/bash/security.go]] is a chain of validators whose design, by its header comment, follows Claude Code's bash permission checks. Each validator returns allow, deny, ask or passthrough, and the first answer that is not passthrough wins ([[go:internal/tools/bash.ValidateWith]], [[go:internal/tools/bash.AllValidators]]). Only the PTY shell tool can run it, and only when it is built with [[go:internal/tools.WithBashSecurity]] ([[file:internal/tools/pty_shell.go#L39-L47]]). Nothing in the main code passes that option: the factory calls the constructor without options at [[file:internal/tools/factory.go#L164]]. So the chain runs only in tests.

## Privilege gate, permissions and ledger

[[go:internal/security.PrivilegeGate]] has two modes, reader and writer ([[file:internal/security/privilege.go#L19-L23]]). Writer mode allows everything. Reader mode allows only the tools that [[go:internal/security.IsWriteLikeTool]] treats as read-only, which since the git merge include the five git insight tools ([[file:internal/security/privilege.go#L80-L87]]). Only [[cli:overkill run]] installs a gate, always in writer mode ([[file:cmd/overkill/run.go#L318-L319]]), and nothing calls [[go:internal/agent.Agent.SetPrivilegeMode]]. The same command creates a PermissionManager and hands it to the scanner ([[file:cmd/overkill/run.go#L222]]), but no code ever calls [[go:internal/security.PermissionManager.Allow]], so no grant ever exists. Both [[feature:permission-escalation-dialogs]] and [[feature:permission-ledger]] are marked "contradicts". [[go:internal/security.Ledger]] can write decisions as JSON lines, but [[go:internal/security.NewLedger]] and [[go:internal/agent.Agent.SetPermissionLedger]] have no callers.

## No execution sandbox

[[cfg:security.sandbox_enabled]] is kept only for config compatibility ([[file:internal/config/config.go#L663-L664]]). [[file:internal/config/security_support.go#L5-L20]] sets SandboxAvailable to false and rejects true with an error. [[go:internal/security.WithSandbox]] would add sandbox deny patterns, but nothing calls it. Feature: [[feature:execution-sandbox]].

## Completion audits, verification and hallucination scan

[[go:internal/audit.Auditor.Audit]] compares a snapshot taken before the work with the workspace now. It runs the build and test checks chosen from the project's manifests, checks each claimed file, and can ask a read-only subagent for a semantic review ([[file:internal/audit/auditor.go#L144-L201]]). [[go:cmd/overkill.newCompletionAuditor]] wires that subagent with a one-child manager. You can reach the auditor through [[slash:core:/audit]], [[cli:overkill audit]] and [[rpc:session.audit]] ([[file:internal/api/audit.go#L43-L55]]). Feature: [[feature:completion-audits]].

[[go:internal/verify.DefaultRegistry]] maps the extensions .go, .toml, .json, .yaml and .yml to verifiers. [[go:internal/verify.VerifyPaths]] runs them on the files a write tool touched. They run from the Claude Code hook in [[go:cmd/overkill.hookPostWrite]], together with the reward-hack check [[go:internal/verify.AuditPaths]], which flags test files written without matching code. They also run in the agent through the verifier adapter ([[file:cmd/overkill/verifier_adapter.go#L52]]). Feature: [[feature:post-write-verification]].

[[go:internal/halluscan.Scanner.Scan]] marks backticked identifiers in a reply that appear nowhere in the evidence, at most five per reply. Only [[cli:overkill run]] installs it, unless `OVERKILL_NO_HALLUSCAN` is set ([[file:cmd/overkill/run.go#L323-L326]]). Feature: [[feature:hallucination-scan]].

## Auth

[[file:internal/auth/auth.go]] holds OAuth device-code flows for Anthropic and Copilot, and token files kept under the user's Overkill folder through [[go:internal/security.SafePath]]. In the main code only [[go:internal/auth.LoadToken]] is used, by [[go:internal/providers.ResolveOAuthAPIKey]]. [[go:internal/auth.StartDeviceFlow]] and [[go:internal/auth.PollForToken]] are called only from tests.

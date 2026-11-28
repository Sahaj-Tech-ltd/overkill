import React, { useMemo, useState, useEffect } from "react";
import { Box, Text, useApp } from "ink";
import { execSync } from "node:child_process";
import { useBackend } from "./hooks/use-backend.ts";
import { useChat } from "./hooks/use-chat.ts";
import { useDialogs } from "./hooks/use-dialogs.ts";
import { useClarifyPoll } from "./hooks/use-clarify-poll.ts";
import { useSidebar } from "./hooks/use-sidebar.ts";
import { useTheme } from "./hooks/use-theme.ts";
import { useToast } from "./hooks/use-toast.ts";
import { log } from "./logger.ts";
import { StatusBar } from "./components/status-bar.tsx";
import { ChatView } from "./components/chat/chat-view.tsx";
import { CommandPalette } from "./components/dialogs/command-palette.tsx";
import { ModelSwitcher } from "./components/dialogs/model-switcher.tsx";
import { SessionManager } from "./components/dialogs/session-manager.tsx";
import { HelpDialog } from "./components/dialogs/help-dialog.tsx";
import { ClarifyDialog } from "./components/dialogs/clarify-dialog.tsx";
import { ToastContainer } from "./components/toast.tsx";
import { Sidebar } from "./components/sidebar/sidebar.tsx";
import { SteerDialog } from "./components/dialogs/steer-dialog.tsx";
import { SlashInputDialog, type SlashPrompt } from "./components/dialogs/slash-input-dialog.tsx";
import { SettingsPanel } from "./components/settings/SettingsPanel.tsx";
import { DashboardCard } from "./components/dashboard/DashboardCard.tsx";
import { SessionPanel } from "./components/sidebar/session-panel.tsx";
import { CoordinationPanel } from "./components/sidebar/coordination-panel.tsx";
import { SelfEvalPanel } from "./components/sidebar/self-eval-panel.tsx";
import { TestPanel } from "./components/sidebar/test-panel.tsx";
import { WizardPanel } from "./components/sidebar/wizard-panel.tsx";
import { QueuePanel } from "./components/sidebar/queue-panel.tsx";
import { TodoPanel } from "./components/sidebar/todo-panel.tsx";
import { SkillsPanel } from "./components/sidebar/skills-panel.tsx";
import { Wizard } from "./components/onboarding/wizard.tsx";
import {
  KeybindingProvider,
  useKeybindings,
} from "./context/KeybindingContext.tsx";
import { allCommands } from "./commands/builtin.ts";
import type { CommandContext } from "./commands/registry.ts";
import type { ModelInfo, SessionInfo, FileChange } from "./backend/types.ts";

function useGitBranch(): string | undefined {
  const [branch, setBranch] = useState<string | undefined>();

  useEffect(() => {
    try {
      const result = execSync("git rev-parse --abbrev-ref HEAD", {
        encoding: "utf-8",
        stdio: ["pipe", "pipe", "pipe"],
      });
      setBranch(result.trim() || undefined);
    } catch {
      // Silently fail — not in a git repo
    }
  }, []);

  return branch;
}

function useConfigExists(backend: ReturnType<typeof useBackend>["backend"]): {
  exists: boolean | null;
  loading: boolean;
} {
  const [exists, setExists] = useState<boolean | null>(null);
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    let cancelled = false;
    backend
      .call<{ exists: boolean }>("config.exists")
      .then((result) => {
        if (!cancelled) {
          setExists(result.exists);
        }
      })
      .catch((err) => {
        log.error("config.exists check failed:", err);
        if (!cancelled) {
          setExists(true);
        }
      })
      .finally(() => {
        if (!cancelled) {
          setLoading(false);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [backend]);

  return { exists, loading };
}

function useVersion(backend: ReturnType<typeof useBackend>["backend"]): string {
  const [version, setVersion] = useState("v3");

  useEffect(() => {
    backend
      .call<{ version: number; app_version?: string }>("health.check")
      .then((result) => {
        // Prefer the binary's release version; fall back to the config
        // schema number for older backends that only report `version`.
        const v = result.app_version || String(result.version);
        // "1.4.0" -> "v1.4.0"; "dev" and "v1.4.0" stay as they are.
        setVersion(/^\d/.test(v) ? "v" + v : v);
      })
      .catch(() => {}); // use default "v3" if health check fails
  }, [backend]);

  return version;
}

/** A plugin command as plugins.status lists it. */
interface PluginCommand {
  name: string;
  plugin: string;
  title?: string;
  description?: string;
}

export function App(): React.JSX.Element {
  const { backend, connected } = useBackend();
  const { exists: configExists, loading: configLoading } =
    useConfigExists(backend);
  const version = useVersion(backend);
  const [onboardingComplete, setOnboardingComplete] = useState(false);
  const [thinkingLevel, setThinkingLevel] = useState<string>("off");
  const [agentMode, setAgentMode] = useState<"plan" | "build">("build");
  const [slashPrompt, setSlashPrompt] = useState<SlashPrompt | null>(null);
  const { show: showToast } = useToast();
  const {
    messages,
    sendMessage,
    cancelMessage,
    clearChat,
    switchSession,
    undoLastExchange,
    retryLastMessage,
    isLoading,
    model,
    provider,
    streamingText,
    queuedMessages,
    statusPhase,
    sessionId,
    lastUserMessage,
    thinkingElapsed,
    turnDuration,
    totalSessionTime,
    fileChanges,
    scrollOffset,
    setScrollOffset,
    draftInjection,
    stashDraft,
  } = useChat(backend);
  const {
    openDialog,
    open,
    close,
    clarifyRequest,
    clarifyOpen,
    clarifyCallback,
    dismissClarify,
    showClarify,
  } = useDialogs();
  useClarifyPoll(backend, showClarify, clarifyOpen);
  const { visible: sidebarVisible, activeTab, toggle, setTab } = useSidebar();
  const { exit } = useApp();
  const { theme, themeName, setTheme, themeError } = useTheme(backend);
  const { toasts } = useToast();
  const gitBranch = useGitBranch();

  const handleModelSelect = (provider: string, model: ModelInfo) => {
    backend
      .call("models.select", { provider, model: model.id })
      .then(() => {
        showToast(`Model: ${model.name}`, "success");
      })
      .catch((err: unknown) => {
        showToast(`Failed: ${(err as Error).message}`, "error");
      });
  };

  const handleSessionSelect = (session: SessionInfo) => {
    backend
      .call("session.load", { id: session.id })
      .then(() => {
        switchSession(session.id);
        showToast(`Session: ${session.name || session.folder}`, "success");
      })
      .catch((err: unknown) => {
        showToast(`Failed: ${(err as Error).message}`, "error");
      });
  };

  const handleOnboardingComplete = () => {
    setOnboardingComplete(true);
  };

  // Build the command list from the registry, capturing current app state.
  // Memoize commandCtx so useMemo below is stable across renders when
  // the individual values haven't changed.
  const commandCtx: CommandContext = useMemo(
    () => ({
      open,
      close,
      exit,
      toggleSidebar: toggle,
      undoLastExchange,
      retryLastMessage,
      backend,
      sessionId,
      themeName,
      setTheme,
      sendMessage: (text: string) => {
        void sendMessage(text);
      },
      promptSlash: (prompt: SlashPrompt) => {
        setSlashPrompt(prompt);
        open("slash-input");
      },
    }),
    [
      sendMessage,
      open,
      close,
      exit,
      toggle,
      undoLastExchange,
      retryLastMessage,
      backend,
      sessionId,
      themeName,
      setTheme,
      sendMessage,
    ],
  );
  const builtinCommands = useMemo(
    () => allCommands(commandCtx),
    [commandCtx],
  );

  // Plugin commands (plugins.status) join the palette. Choosing one sends
  // "/<name>" to the agent, which hands it to the plugin.
  const [pluginCommands, setPluginCommands] = useState<PluginCommand[]>([]);
  useEffect(() => {
    if (!connected) return;
    let cancelled = false;
    backend
      .call<{ enabled?: boolean; commands?: PluginCommand[] }>(
        "plugins.status",
        {},
      )
      .then((res) => {
        if (cancelled) return;
        setPluginCommands(
          res?.enabled && Array.isArray(res.commands) ? res.commands : [],
        );
      })
      .catch(() => {
        if (!cancelled) setPluginCommands([]);
      });
    return () => {
      cancelled = true;
    };
  }, [backend, connected]);
  const commands = useMemo(
    () => [
      ...builtinCommands,
      ...pluginCommands.map((c) => ({
        id: `plugin:${c.plugin}:${c.name}`,
        title: `/${c.name}`,
        description: `${c.description || c.title || "Plugin command"} (plugin ${c.plugin})`,
        action: () => {
          sendMessage(`/${c.name}`).catch((err: unknown) => {
            showToast(`Failed: ${(err as Error).message}`, "error");
          });
        },
      })),
    ],
    [builtinCommands, pluginCommands, sendMessage, showToast],
  );

  const isDialogOpen = openDialog !== null;

  useKeybindings(
    {
      "global:commandPalette": () => {
        if (!isDialogOpen) open("command-palette");
      },
      "global:settings": () => {
        if (isDialogOpen) close();
        else open("settings");
      },
      "global:toggleSidebar": () => toggle(),
      "global:dashboard": () => {
        if (isDialogOpen && openDialog !== "dashboard") close();
        else if (openDialog === "dashboard") close();
        else open("dashboard");
      },
      "global:quit": () => exit(),
      "global:cycleThinking": () => {
        const levels = ["off", "minimal", "low", "medium", "high", "x-high"];
        const idx = levels.indexOf(thinkingLevel);
        const next = levels[(idx + 1) % levels.length]!;
        setThinkingLevel(next);
        backend
          .call("thinking.set_level", { level: next })
          .catch((err: unknown) => {
            log.error("thinking.set_level failed:", err);
          });
        showToast(`Thinking: ${next}`, "info");
      },
      "global:toggleMode": () => {
        const next = agentMode === "plan" ? "build" : "plan";
        setAgentMode(next);
        backend.call("mode.set", { mode: next }).catch((err: unknown) => {
          log.error("mode.set failed:", err);
        });
        showToast(`Mode: ${next}`, next === "plan" ? "warning" : "success");
      },
    },
    { context: "App", isActive: true },
  );

  // Show loading while checking config
  if (configLoading) {
    return (
      <Box
        flexDirection="column"
        width="100%"
        height="100%"
        alignItems="center"
        justifyContent="center"
      >
        <Text color={theme.warning}>Checking configuration...</Text>
      </Box>
    );
  }

  // Show onboarding wizard if no config exists
  if (!configExists && !onboardingComplete) {
    return (
      <Box flexDirection="column" width="100%" height="100%">
        <Wizard backend={backend} onComplete={handleOnboardingComplete} />
      </Box>
    );
  }

  return (
    <KeybindingProvider>
      <Box flexDirection="column" width="100%" height="100%">
        {themeError&&<Text color={theme.error}>{themeError}</Text>}
        {/* Main area: Chat + Sidebar */}
        <Box flexDirection="row" flexGrow={1} width="100%" overflow="hidden">
          <ChatView
            messages={messages}
            sendMessage={sendMessage}
            onCancel={cancelMessage}
            clearChat={clearChat}
            isLoading={isLoading}
            streamingText={streamingText}
            model={model}
            provider={provider}
            onOpenPalette={() => open("command-palette")}
            isDialogOpen={isDialogOpen}
            inputFocused={!sidebarVisible}
            userMessage={lastUserMessage}
            statusPhase={statusPhase}
            thinkingElapsed={thinkingElapsed}
            theme={theme}
            scrollOffset={scrollOffset}
            onScrollChange={setScrollOffset}
            fileChanges={fileChanges}
            draftInjection={draftInjection}
            onStash={stashDraft}
          />
          <Sidebar
            title={sessionId || "Overkill"}
            directory={process.cwd()}
            branch={gitBranch}
            isInputFocused={!sidebarVisible || isDialogOpen}
            files={fileChanges.map(
              (fc: { path: string; added: number; removed: number }) => ({
                file: fc.path.split("/").pop() ?? fc.path,
                additions: fc.added,
                deletions: fc.removed,
              }),
            )}
            version={version}
            activeTab={activeTab}
            onTabChange={setTab}
            panels={{
              todos: <TodoPanel key={sessionId} sessionId={sessionId} active={sidebarVisible && activeTab === "todos" && !isDialogOpen} backend={backend} />,
              skills: <SkillsPanel active={sidebarVisible && activeTab === "skills" && !isDialogOpen} backend={backend} />,
              sessions: <SessionPanel backend={backend} currentSessionId={sessionId} onSessionSelect={handleSessionSelect} active={sidebarVisible && !isDialogOpen} refreshKey={isLoading ? -1 : messages.length} />,
              agents: <CoordinationPanel backend={backend} sessionId={sessionId} active={sidebarVisible && activeTab === "agents" && !isDialogOpen} />,
              "self-eval": <SelfEvalPanel backend={backend} sessionId={sessionId} />,
              tests: <TestPanel backend={backend} sessionId={sessionId} />,
              wizard: <WizardPanel backend={backend} />,
              queue: <QueuePanel backend={backend} sessionId={sessionId} />,
            }}
          />
        </Box>

        {/* Bottom status bar — matches OpenCode footer */}
        <StatusBar
          directory={process.cwd()}
          branch={gitBranch}
          connected={connected}
          theme={theme}
        />
      </Box>

      {/* Toast notifications */}
      <ToastContainer toasts={toasts} />

      {/* Dialog overlays */}
      <CommandPalette
        open={openDialog === "command-palette"}
        onClose={close}
        commands={commands}
      />
      <ModelSwitcher
        open={openDialog === "model-switcher"}
        onClose={close}
        backend={backend}
        onSelect={handleModelSelect}
      />
      <SessionManager
        open={openDialog === "session-manager"}
        onClose={close}
        backend={backend}
        onSessionSelect={handleSessionSelect}
      />
      <HelpDialog open={openDialog === "help"} onClose={close} />
      <SteerDialog
        open={openDialog === "steer"}
        onClose={close}
        onSubmit={(msg) => {
          backend.steer(sessionId, msg).catch((err: unknown) => {
            log.error("steer failed:", err);
          });
        }}
      />
      <SlashInputDialog
        open={openDialog === "slash-input"}
        prompt={slashPrompt}
        onClose={close}
        onSubmit={(message) => {
          void sendMessage(message);
        }}
      />
      <SteerDialog
        open={openDialog === "btw"}
        onClose={close}
        title="Side Question (/btw)"
        prompt="Ask without changing the chat: read-only, answered from this chat's context. Promote it afterwards with /btw promote."
        placeholder="Type your question, press Enter to ask..."
        onSubmit={(question) => {
          sendMessage(`/btw ${question}`).catch((err: unknown) => log.error("btw failed:", err));
        }}
      />
      <SteerDialog
        open={openDialog === "rollback"}
        onClose={close}
        title="Roll Back to Git Snapshot"
        prompt="Snapshot number from /snapshots (0 = latest) or a commit hash. The current state is snapshotted first."
        placeholder="0"
        onSubmit={(target) => {
          sendMessage(`/rollback ${target}`).catch((err: unknown) => log.error("rollback failed:", err));
        }}
      />
      <SettingsPanel
        open={openDialog === "settings"}
        onClose={close}
        backend={backend}
      />
      <DashboardCard
        sessionId={sessionId}
        open={openDialog === "dashboard"}
        onClose={close}
        backend={backend}
      />
      <ClarifyDialog
        open={clarifyOpen}
        request={clarifyRequest}
        onAnswer={(answer, index) => {
          if (clarifyCallback) {
            clarifyCallback(answer, index);
          }
          dismissClarify();
        }}
        onCancel={() => {
          // Send a cancel signal to unblock the agent.
          if (clarifyCallback) {
            clarifyCallback("", -1, true);
          }
          dismissClarify();

        }}
      />
    </KeybindingProvider>
  );
}

// test

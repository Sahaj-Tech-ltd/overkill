import { useState, useCallback, useRef, useEffect } from "react";
import type { BackendClient } from "../backend/client.ts";
import type { Message, StreamEvent, FileChange } from "../backend/types.ts";
import { log } from "../logger.ts";
import { parseStashCommand, runStashCommand, stashSave } from "../lib/stash-command.ts";

export interface UseChatResult {
  messages: Message[];
  sendMessage: (text: string) => Promise<void>;
  cancelMessage: () => void;
  clearChat: () => void;
  switchSession: (id: string) => void;
  undoLastExchange: () => void;
  retryLastMessage: () => void;
  isLoading: boolean;
  error: string | null;
  model?: string;
  provider?: string;
  streamingText?: string;
  reasoning?: string;
  queuedMessages: number;
  statusPhase?: string;
  sessionId: string;
  /** The user's last message (for Memo banner context) */
  lastUserMessage?: string;
  /** Seconds elapsed since isLoading became true */
  thinkingElapsed: number;
  /** Duration of the last completed turn in ms */
  turnDuration?: number;
  /** Cumulative time of all completed turns in ms */
  totalSessionTime: number;
  /** Files changed during the current/last turn */
  fileChanges: FileChange[];
  /** Virtual scroll offset (0 = bottom, >0 = scrolled up) */
  scrollOffset: number;
  /** Set scroll offset for virtual scrolling */
  setScrollOffset: (offset: number) => void;
  /** Text to put back in the input box (from /stash pop); nonce changes each time. */
  draftInjection?: { text: string; nonce: number };
  /** Stash the input box's draft (Ctrl+S). Resolves true when saved. */
  stashDraft: (text: string) => Promise<boolean>;
}

let _nextSessionId = 0;
let _nextMsgId = 0;

function newMsgId(): string {
  return `msg-${Date.now()}-${++_nextMsgId}`;
}

/** Known file-modifying tool names to track for the file change bar */
const FILE_TOOL_NAMES = new Set([
  "write_file",
  "write",
  "create_file",
  "file_write",
  "patch",
  "edit_file",
  "replace",
  "sed",
  "file_edit",
  "update_file",
]);

/** Try to extract a file path from tool input (JSON or plain string) */
function tryExtractPath(input: unknown): string | undefined {
  if (typeof input === "string") {
    try {
      const parsed = JSON.parse(input);
      return tryExtractPath(parsed);
    } catch {
      // Not JSON, check if it looks like a path
      if (
        input.startsWith("/") ||
        input.startsWith("./") ||
        input.startsWith("~/")
      ) {
        return input;
      }
      return undefined;
    }
  }
  if (input && typeof input === "object" && !Array.isArray(input)) {
    const obj = input as Record<string, unknown>;
    if (typeof obj.path === "string") return obj.path;
    if (typeof obj.file === "string") return obj.file;
    if (typeof obj.filePath === "string") return obj.filePath;
    if (typeof obj.file_path === "string") return obj.file_path;
    if (typeof obj.filename === "string") return obj.filename;
  }
  return undefined;
}

/** Estimate line delta from tool output */
function estimateDelta(
  output: string | undefined,
  input: unknown,
): { added: number; removed: number } {
  let added = 0;
  let removed = 0;

  if (output) {
    try {
      const parsed = JSON.parse(output);
      if (parsed && typeof parsed === "object") {
        if (typeof parsed.lines_added === "number") added = parsed.lines_added;
        if (typeof parsed.lines_removed === "number")
          removed = parsed.lines_removed;
        if (typeof parsed.added === "number") added = parsed.added;
        if (typeof parsed.removed === "number") removed = parsed.removed;
        if (typeof parsed.additions === "number") added = parsed.additions;
        if (typeof parsed.deletions === "number") removed = parsed.deletions;
      }
    } catch {
      // Not JSON — count output lines as rough estimate
      added = output.split("\n").length;
    }
  }

  // If we couldn't get deltas from output, try the input content
  if (
    added === 0 &&
    removed === 0 &&
    input &&
    typeof input === "object" &&
    !Array.isArray(input)
  ) {
    const obj = input as Record<string, unknown>;
    if (typeof obj.content === "string") {
      added = obj.content.split("\n").length;
    }
    if (
      typeof obj.new_string === "string" &&
      typeof obj.old_string === "string"
    ) {
      added = obj.new_string.split("\n").length;
      removed = obj.old_string.split("\n").length;
    }
  }

  return { added, removed };
}

const ADVISORY_TITLES: Record<string, string> = {
  red_team_recommended: "Red-team review recommended",
  reflexion: "Reflection",
  speculation_ready: "Suggested next step",
  self_evaluation: "Self-evaluation",
};

// speculation.next waits at most this long server-side (the server also caps
// it at the speculation engine's own limit); the RPC times out a bit later.
const SPECULATION_WAIT_MS = 25_000;

interface SpeculationNext {
  available?: boolean;
  state?: string;
  summary?: string;
}

/** One-line system note for an advisory stream event, or null to skip it. */
export function advisoryNote(type: string, content?: string): string | null {
  const detail = (content ?? "").trim();
  const title = ADVISORY_TITLES[type];
  if (type === "advisory") return detail ? `⚑ ${detail}` : null;
  // Iteration progress already shows in the status line.
  if (type === "self_evaluation" && !detail) return null;
  if (!title) return null;
  return detail ? `⚑ ${title}: ${detail}` : `⚑ ${title}`;
}

export function useChat(backend: BackendClient): UseChatResult {
  const [messages, setMessages] = useState<Message[]>([]);
  const [draftInjection, setDraftInjection] = useState<{ text: string; nonce: number } | undefined>(undefined);
  const [isLoading, setIsLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [model, setModel] = useState<string | undefined>();
  const [provider, setProvider] = useState<string | undefined>();
  const [streamingText, setStreamingText] = useState<string | undefined>();
  const [reasoning, setReasoning] = useState<string | undefined>();
  const [queuedMessages, setQueuedMessages] = useState(0);
  const [statusPhase, setStatusPhase] = useState<string | undefined>();
  const [lastUserMessage, setLastUserMessage] = useState<string | undefined>();
  const [thinkingElapsed, setThinkingElapsed] = useState(0);
  const [turnDuration, setTurnDuration] = useState<number | undefined>();
  const [totalSessionTime, setTotalSessionTime] = useState(0);
  const [fileChanges, setFileChanges] = useState<FileChange[]>([]);
  const [scrollOffset, setScrollOffset] = useState(0);

  const thinkingStartRef = useRef<number>(0);
  const thinkingTimerRef = useRef<ReturnType<typeof setInterval> | null>(null);
  const turnStartRef = useRef<number>(0);
  const reasoningStartRef = useRef<number>(0);
  const reasoningDurationRef = useRef<number>(0);
  const hasReasoningRef = useRef(false);

  // B122: Use refs for state values that retryLastMessage reads inside
  // setTimeout to avoid stale closures.
  const isLoadingRef = useRef(false);
  // Keep the ref in sync with the state.
  const syncIsLoading = (v: boolean) => {
    isLoadingRef.current = v;
    setIsLoading(v);
  };

  // B147: Store retry timeout ID so we can clear it on unmount, preventing
  // setState calls on unmounted components.
  const retryTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  // B017: Clean up thinking timer and retry timeout on unmount so they
  // don't fire after the component is gone.
  useEffect(() => {
    return () => {
      if (thinkingTimerRef.current) {
        clearInterval(thinkingTimerRef.current);
        thinkingTimerRef.current = null;
      }
      if (retryTimeoutRef.current) {
        clearTimeout(retryTimeoutRef.current);
        retryTimeoutRef.current = null;
      }
    };
  }, []);

  // Generate a local session ID so undo/retry can target the right agent.
  const sessionIdRef = useRef<string>(`tui-${Date.now()}-${++_nextSessionId}`);

  const sendMessage = useCallback(
    async (text: string) => {
      if (isLoadingRef.current) return;

      // $shell pass-through: execute commands directly, bypass agent loop.
      // $ git status / $shell ls -la — runs in CWD, output added as system msg.
      if (/^\\$(\\s|shell\\s)/.test(text)) {
        const cmdText = text.replace(/^\\$\\s*(shell\\s+)?/, "").trim();
        const userMsg: Message = {
          id: newMsgId(),
          role: "user",
          content: text,
          startTime: Date.now(),
        };
        setMessages((prev) => [...prev, userMsg]);
        try {
          const { execSync } = await import("child_process");
          const output = execSync(cmdText, {
            cwd: process.cwd(),
            timeout: 900_000,
            maxBuffer: 10 * 1024 * 1024,
            encoding: "utf-8",
          });
          const resultMsg: Message = {
            id: newMsgId(),
            role: "system",
            content: `\`\`\`\n$ ${cmdText}\n${(output || "(no output)").trim()}\n\`\`\``,
            startTime: Date.now(),
          };
          setMessages((prev) => [...prev, resultMsg]);
        } catch (err: unknown) {
          const e = err as {
            status?: unknown;
            stderr?: unknown;
            message?: string;
          };
          const status = typeof e.status === "number" ? String(e.status) : "?";
          const detail = (
            typeof e.stderr === "string" ? e.stderr : (e.message ?? "")
          ).trim();
          const errMsg: Message = {
            id: newMsgId(),
            role: "system",
            content: `\`\`\`\n$ ${cmdText}\n[exit ${status}] ${detail}\n\`\`\``,
            startTime: Date.now(),
          };
          setMessages((prev) => [...prev, errMsg]);
        }
        return;
      }

      // /stash, /stash list, /stash pop [n]: the draft stash (stash.* RPCs);
      // never sent to the agent.
      const stashCommand = parseStashCommand(text);
      if (stashCommand) {
        let content: string;
        try {
          const outcome = await runStashCommand(backend, stashCommand);
          content = outcome.message;
          if (outcome.restore !== undefined) {
            setDraftInjection({ text: outcome.restore, nonce: Date.now() });
          }
        } catch (err: unknown) {
          content = `⚠️ Stash failed: ${(err as Error).message}`;
        }
        setMessages((prev) => [
          ...prev,
          { id: newMsgId(), role: "user", content: text, startTime: Date.now() },
          { id: newMsgId(), role: "system", content, startTime: Date.now() },
        ]);
        return;
      }

      // /doom — TUI-only easter egg. Shows controls then launches DOOM in browser.
      if (/^\/doom/.test(text)) {
        const controlsMsg: Message = {
          id: newMsgId(),
          role: "system",
          content: `🎮 **DOOM**\n\nControls: **WASD** move · **Arrows** turn · **Space** fire · **E** use\n**1-7** weapons · **Shift** run · **ESC** exit\n\nHit **Ctrl+Enter** to launch.`,
          startTime: Date.now(),
        };
        setMessages((prev) => [...prev, controlsMsg]);

        // Launch DOOM after a brief pause so the user sees the controls.
        setTimeout(async () => {
          const port = process.env["OVERKILL_API_PORT"] ?? "8687";
          const { exec } = await import("node:child_process");
          const url = `http://localhost:${port}/doom`;
          const plat = process.platform;
          const cmd =
            plat === "darwin"
              ? `open "${url}"`
              : plat === "win32"
                ? `start "" "${url}"`
                : `xdg-open "${url}"`;
          exec(cmd, (err: any) => {
            if (err) {
              const errMsg: Message = {
                id: newMsgId(),
                role: "system",
                content: `❌ Couldn't open browser: ${err.message}`,
                startTime: Date.now(),
              };
              setMessages((prev) => [...prev, errMsg]);
            }
          });
        }, 800);

        // Return the user message as a system note so it doesn't hit the agent.
        const doomMsg: Message = {
          id: newMsgId(),
          role: "user",
          content: text,
          startTime: Date.now(),
        };
        setMessages((prev) => [...prev, doomMsg]);
        return;
      }

      const userMsg: Message = {
        id: newMsgId(),
        role: "user",
        content: text,
        startTime: Date.now(),
      };
      setMessages((prev) => [...prev, userMsg]);
      syncIsLoading(true);
      setError(null);
      setStreamingText("");
      setReasoning(undefined);
      setQueuedMessages(1);
      setLastUserMessage(text);

      // Start thinking timer
      const now = Date.now();
      thinkingStartRef.current = now;
      turnStartRef.current = now;
      setThinkingElapsed(0);
      setTurnDuration(undefined);
      setFileChanges([]);
      reasoningDurationRef.current = 0;
      reasoningStartRef.current = 0;
      hasReasoningRef.current = false;
      // Auto-scroll to bottom on new message
      setScrollOffset(0);

      thinkingTimerRef.current = setInterval(() => {
        setThinkingElapsed(
          Math.floor((Date.now() - thinkingStartRef.current) / 1000),
        );
      }, 250);

      // Create placeholder assistant message
      const assistantMsg: Message = {
        id: newMsgId(),
        role: "assistant",
        content: "",
        startTime: now,
      };
      setMessages((prev) => [...prev, assistantMsg]);

      try {
        let accumulatedText = "";
        let reasoningText = "";

        for await (const event of backend.streamCall("agent.send", {
          message: text,
          session_id: sessionIdRef.current,
        })) {
          switch (event.type) {
            case "status":
              if (event.phase) {
                setStatusPhase(event.phase);
              }
              break;

            case "text":
              // If we were in reasoning phase, compute duration
              if (reasoningStartRef.current > 0) {
                reasoningDurationRef.current =
                  Date.now() - reasoningStartRef.current;
                reasoningStartRef.current = 0;
              }
              if (event.content) {
                accumulatedText += event.content;
                setStreamingText(accumulatedText);
                // Update the last message progressively
                setMessages((prev) => {
                  const updated = [...prev];
                  updated[updated.length - 1] = {
                    ...updated[updated.length - 1],
                    content: accumulatedText,
                  };
                  return updated;
                });
              }
              break;

            case "advisory":
            case "red_team_recommended":
            case "reflexion":
            case "speculation_ready":
            case "self_evaluation": {
              // Show agent advisories as a system note above the reply in
              // progress (the reply stays the last message).
              const note = advisoryNote(event.type, event.content);
              if (note) {
                setMessages((prev) => {
                  if (prev.length === 0) return prev;
                  const last = prev[prev.length - 1]!;
                  return [
                    ...prev.slice(0, -1),
                    { id: newMsgId(), role: "system", content: note },
                    last,
                  ];
                });
              }
              break;
            }

            case "reasoning":
              if (event.content) {
                // Track reasoning start time
                if (!hasReasoningRef.current) {
                  reasoningStartRef.current = Date.now();
                  hasReasoningRef.current = true;
                }
                reasoningText += event.content;
                setReasoning(reasoningText);
              }
              break;

            case "tool_call":
              // If we were in reasoning phase, compute duration
              if (reasoningStartRef.current > 0) {
                reasoningDurationRef.current =
                  Date.now() - reasoningStartRef.current;
                reasoningStartRef.current = 0;
              }
              // Extract file changes
              if (event.name && FILE_TOOL_NAMES.has(event.name)) {
                const path = tryExtractPath(event.input);
                if (path) {
                  const { added, removed } = estimateDelta(
                    event.output,
                    event.input,
                  );
                  setFileChanges((prev) => {
                    // Avoid duplicate entries for same path within a turn
                    const existing = prev.findIndex((fc) => fc.path === path);
                    if (existing >= 0) {
                      const updated = [...prev];
                      updated[existing] = {
                        ...updated[existing],
                        added: updated[existing].added + added,
                        removed: updated[existing].removed + removed,
                        timestamp: Date.now(),
                      };
                      return updated;
                    }
                    return [
                      ...prev,
                      { path, added, removed, timestamp: Date.now() },
                    ];
                  });
                }
              }
              // Append tool call info to the streaming text
              if (event.name) {
                const toolCallText = `\n\n🔧 Calling tool: **${event.name}**`;
                accumulatedText += toolCallText;
                setStreamingText(accumulatedText);
                setMessages((prev) => {
                  const updated = [...prev];
                  updated[updated.length - 1] = {
                    ...updated[updated.length - 1],
                    content: accumulatedText,
                  };
                  return updated;
                });
              }
              break;

            case "done": {
              // Evaluation and output filters can replace the streamed draft.
              if (typeof event.response === "string") {
                accumulatedText = event.response;
              }
              // Compute final reasoning duration
              if (reasoningStartRef.current > 0) {
                reasoningDurationRef.current =
                  Date.now() - reasoningStartRef.current;
                reasoningStartRef.current = 0;
              }
              // Compute turn duration
              const turnDurationMs = Date.now() - turnStartRef.current;
              setTurnDuration(turnDurationMs);
              // Accumulate session total time
              setTotalSessionTime((prev) => prev + turnDurationMs);

              if (event.model) {
                const parts = event.model.split("/");
                if (parts.length >= 2) {
                  setProvider(parts[0]);
                  setModel(parts.slice(1).join("/"));
                } else {
                  setModel(event.model);
                }
              }
              // Finalize the message with all metadata
              setMessages((prev) => {
                const updated = [...prev];
                if (updated.length > 0) {
                  updated[updated.length - 1] = {
                    ...updated[updated.length - 1],
                    content: accumulatedText,
                    reasoning: reasoningText || undefined,
                    reasoningDuration:
                      reasoningDurationRef.current || undefined,
                    turnDuration: turnDurationMs,
                    startTime: turnStartRef.current,
                  };
                }
                return updated;
              });
              // Idle-time speculation (feature flag "speculation") predicts
              // the next request after the turn ends, so it is fetched with
              // speculation.next rather than arriving on this stream.
              if (!event.blocked) {
                const turnSession = sessionIdRef.current;
                backend
                  .call<SpeculationNext>(
                    "speculation.next",
                    { session_id: turnSession, wait_ms: SPECULATION_WAIT_MS },
                    { timeoutMs: SPECULATION_WAIT_MS + 5_000 },
                  )
                  .then((r) => {
                    if (r?.state !== "ready" || !r.summary) return;
                    if (sessionIdRef.current !== turnSession || isLoadingRef.current) return;
                    const note = advisoryNote("speculation_ready", r.summary);
                    if (note) {
                      setMessages((prev) => [
                        ...prev,
                        { id: newMsgId(), role: "system", content: note },
                      ]);
                    }
                  })
                  .catch(() => {});
              }
              break;
            }

            case "error":
              throw new Error(event.message ?? "Unknown stream error");
          }
        }
      } catch (err) {
        const errorMessage = (err as Error).message;
        setError(errorMessage);
        // Replace the placeholder with an error message
        setMessages((prev) => {
          const updated = [...prev];
          if (
            updated.length > 0 &&
            updated[updated.length - 1].role === "assistant"
          ) {
            if (updated[updated.length - 1].content === "") {
              // Remove empty placeholder
              updated.pop();
            }
          }
          updated.push({
            id: newMsgId(),
            role: "system",
            content: `Error: ${errorMessage}`,
          });
          return updated;
        });
        setStreamingText(undefined);
        setReasoning(undefined);
      } finally {
        syncIsLoading(false);
        setStreamingText(undefined);
        setQueuedMessages(0);
        // Stop thinking timer
        if (thinkingTimerRef.current) {
          clearInterval(thinkingTimerRef.current);
          thinkingTimerRef.current = null;
        }
      }
    },
    [backend],
  );

  const clearChat = useCallback(() => {
    setMessages([]);
    setError(null);
    setStreamingText(undefined);
    setReasoning(undefined);
    setQueuedMessages(0);
    setFileChanges([]);
    setTurnDuration(undefined);
    setTotalSessionTime(0);
    setScrollOffset(0);
    // Rotate session ID on clear so old agent history doesn't leak.
    sessionIdRef.current = `tui-${Date.now()}-${++_nextSessionId}`;
  }, []);

  const switchSession = useCallback((id: string) => {
    if (isLoadingRef.current) throw new Error("Wait for the current turn before switching sessions.");
    clearChat();
    sessionIdRef.current = id;
  }, [clearChat]);

  const undoLastExchange = useCallback(() => {
    // Remove the last user→assistant exchange from local messages.
    setMessages((prev) => {
      const updated = [...prev];
      // Walk backwards: remove assistant messages and then the last user message.
      while (
        updated.length > 0 &&
        updated[updated.length - 1].role === "assistant"
      ) {
        updated.pop();
      }
      if (updated.length > 0 && updated[updated.length - 1].role === "user") {
        updated.pop();
      }
      return updated;
    });

    // Tell the server to pop the last exchange from agent history.
    backend.undo(sessionIdRef.current).catch((err: unknown) => {
      log.error("undo failed:", err);
    });
  }, [backend]);

  const cancelMessage = useCallback(() => {
    if (!isLoadingRef.current) return;
    backend.cancel();
    backend
      .call("agent.abort", { session_id: sessionIdRef.current })
      .catch((err: unknown) => {
        log.error("agent.abort failed:", err);
      });
  }, [backend]);

  const retryLastMessage = useCallback(() => {
    // B122: Guard with ref instead of stale closure isLoading.
    if (isLoadingRef.current) return;

    // Find the last user message, then undo everything after it and resend.
    setMessages((prev) => {
      // Walk backwards to find the last user message.
      let lastUserIdx = -1;
      for (let i = prev.length - 1; i >= 0; i--) {
        if (prev[i].role === "user") {
          lastUserIdx = i;
          break;
        }
      }

      if (lastUserIdx < 0) return prev;

      const lastUserMsg = prev[lastUserIdx];
      const text = lastUserMsg.content;

      // Truncate to just before the last user message.
      const truncated = prev.slice(0, lastUserIdx);

      // Resend the message (async, outside setState).
      retryTimeoutRef.current = setTimeout(() => {
        sendMessage(text).catch((e: unknown) => {
          log.error("pop_and_resend: sendMessage failed:", e);
        });
      }, 0);

      return truncated;
    });

    // Also tell the server to undo, since retry will resend.
    backend.undo(sessionIdRef.current).catch((err: unknown) => {
      log.error("undo (retry) failed:", err);
    });
  }, [backend, sendMessage]);

  const stashDraft = useCallback(
    async (text: string): Promise<boolean> => {
      if (!text.trim()) return false;
      let content: string;
      let saved = false;
      try {
        content = (await stashSave(backend, text)).message;
        saved = true;
      } catch (err: unknown) {
        content = `⚠️ Stash failed: ${(err as Error).message}`;
      }
      setMessages((prev) => [...prev, { id: newMsgId(), role: "system", content, startTime: Date.now() }]);
      return saved;
    },
    [backend],
  );

  return {
    draftInjection,
    stashDraft,
    messages,
    sendMessage,
    cancelMessage,
    clearChat,
    undoLastExchange,
    retryLastMessage,
    isLoading,
    error,
    model,
    provider,
    streamingText,
    reasoning,
    queuedMessages,
    statusPhase,
    switchSession,
    sessionId: sessionIdRef.current,
    lastUserMessage,
    thinkingElapsed,
    turnDuration,
    totalSessionTime,
    fileChanges,
    scrollOffset,
    setScrollOffset,
  };
}

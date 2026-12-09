import React, {
  useState,
  useEffect,
  useMemo,
  useCallback,
  useRef,
} from "react";
import { Box, Text, useInput, useFocus } from "ink";
import { SearchBox } from "./SearchBox.tsx";
import { useSearchInput } from "../../hooks/useSearchInput.ts";
import type { BackendClient } from "../../backend/client.ts";
import { log } from "../../logger.ts";
import { useTheme } from "../../hooks/use-theme.ts";
import type { Theme } from "../../themes/definitions.ts";

// ─── Types ─────────────────────────────────────────────────────────────────

type Setting =
  | {
      id: string;
      label: string;
      type: "boolean";
      value: boolean;
      onChange: (v: boolean) => void;
    }
  | {
      id: string;
      label: string;
      type: "enum";
      value: string;
      options: string[];
      /** Display text per option value; the raw value is shown when absent. */
      optionLabels?: Record<string, string>;
      onChange: (v: string) => void;
    }
  | {
      id: string;
      label: string;
      type: "managedEnum";
      value: string;
      /** Shown while editing, e.g. "number or unlimited". */
      hint?: string;
      onChange: (v: string) => void;
    }
  | {
      id: string;
      label: string;
      type: "text";
      value: string;
    };

// security.autonomy_level values accepted by internal/config/validate.go,
// with what each one does. Applies to sessions started after the change.
export const AUTONOMY_LEVELS = [
  "supervised",
  "safe",
  "yolo",
  "auto",
  "readonly",
  "full",
];
export const AUTONOMY_LABELS: Record<string, string> = {
  supervised: "Default — runs tools without asking",
  safe: "Safe — asks before every tool",
  yolo: "Yolo — asks only for dangerous commands",
  auto: "Auto — never asks, reviews its own answers",
  readonly: "Read-only — blocks every write",
  full: "Full — runs tools without asking",
};

interface ConfigTabProps {
  backend: BackendClient;
  contentHeight: number;
}

interface ConfigResponse {
  version: number;
  agent: {
    default_provider: string;
    default_model: string;
    max_output_tokens: number;
    spec_driven: boolean;
  };
  ui: {
    animations: boolean;
  };
  thinking: {
    level: string;
    /** Budget a request carries now (0 while thinking is off). */
    budget_tokens: number;
    /** Configured override; null/absent = the level's default budget. */
    budget_tokens_override?: number | null;
    level_budget_tokens?: number;
  };
  system_prompt: string;
  security?: {
    autonomy_level?: string;
    sandbox_enabled?: boolean;
    bash_validators?: boolean;
    /** Docker answers and the image is usable (internal/api/safety_walls.go). */
    sandbox_available?: boolean;
    sandbox_status?: string;
    sandbox_reason?: string;
  };
  deploy_hours?: {
    enabled?: boolean;
    action?: string;
    /** Configured windows and scope in words (internal/api/exclusives_config.go). */
    summary?: string;
    /** The risky window in force right now, when one is. */
    active_window?: string;
  };
  loop_detection?: {
    enabled?: boolean;
    action?: string;
  };
  session?: {
    auto_title?: boolean;
    max_sessions?: number;
    archive_dir?: string;
    retention?: {
      last_run?: string;
      last_archived?: number;
      last_error?: string;
    };
  };
  git_snapshots?: {
    enabled?: boolean;
    keep?: number;
  };
  autocommit?: {
    test_pass?: boolean;
    build_green?: boolean;
    lint_clean?: boolean;
    patch_applied?: boolean;
  };
  cost?: {
    daily_limit?: number;
  };
  compaction?: {
    soft_trigger?: number;
    hard_trigger?: number;
  };
}

// ─── Fuzzy matching ────────────────────────────────────────────────────────

function fuzzyMatch(
  query: string,
  text: string,
): { score: number; indices: number[] } {
  const lowerQuery = query.toLowerCase();
  const lowerText = text.toLowerCase();

  if (lowerQuery.length === 0) return { score: 1, indices: [] };

  let qi = 0;
  const indices: number[] = [];
  let score = 0;
  let lastMatchIdx = -1;

  for (let ti = 0; ti < lowerText.length && qi < lowerQuery.length; ti++) {
    if (lowerText[ti] === lowerQuery[qi]) {
      indices.push(ti);
      if (lastMatchIdx === ti - 1) {
        score += 2;
      } else {
        score += 1;
      }
      if (ti === 0 || lowerText[ti - 1] === " " || lowerText[ti - 1] === "/") {
        score += 2;
      }
      lastMatchIdx = ti;
      qi++;
    }
  }

  if (qi < lowerQuery.length) return { score: -1, indices: [] };
  return { score, indices };
}

// highlightText renders a label with match ranges emphasised. The theme is a
// parameter: this is a plain helper, and calling useTheme() here broke the
// Rules of Hooks as soon as the first search match appeared.
function highlightText(theme: Theme, text: string, indices: number[]): React.JSX.Element[] {
  if (indices.length === 0) return [<Text key={0}>{text}</Text>];

  const parts: React.JSX.Element[] = [];
  let lastIdx = 0;
  const indexSet = new Set(indices);

  for (let i = 0; i < text.length; i++) {
    if (indexSet.has(i)) {
      if (i > lastIdx) {
        parts.push(<Text key={`t-${lastIdx}`}>{text.slice(lastIdx, i)}</Text>);
      }
      parts.push(
        <Text key={`h-${i}`} color={theme.accent} bold>
          {text[i]}
        </Text>,
      );
      lastIdx = i + 1;
    }
  }

  if (lastIdx < text.length) {
    parts.push(<Text key={`t-${lastIdx}`}>{text.slice(lastIdx)}</Text>);
  }

  return parts;
}

// ─── Helpers ───────────────────────────────────────────────────────────────

function buildPatch(path: string[], value: unknown): Record<string, unknown> {
  const patch: Record<string, unknown> = {};
  let current = patch;
  for (let i = 0; i < path.length - 1; i++) {
    const level: Record<string, unknown> = {};
    current[path[i]!] = level;
    current = level;
  }
  current[path[path.length - 1]!] = value;
  return patch;
}

function setNested(obj: object, path: string[], value: unknown): void {
  let current: Record<string, unknown> = obj as Record<string, unknown>;
  for (let i = 0; i < path.length - 1; i++) {
    if (!current[path[i]!] || typeof current[path[i]!] !== "object") {
      current[path[i]!] = {} as Record<string, unknown>;
    }
    current = current[path[i]!] as Record<string, unknown>;
  }
  current[path[path.length - 1]!] = value;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}

// ─── Component ─────────────────────────────────────────────────────────────

export function ConfigTab({
  backend,
  contentHeight,
}: ConfigTabProps): React.JSX.Element {
  const { theme } = useTheme();
  // Ink 6 only marks a pane focused when something focuses it; the settings
  // pane is the active surface, so it claims focus itself.
  const { isFocused } = useFocus({ isActive: true, autoFocus: true });

  // ─── State ─────────────────────────────────────────────────────────────
  const [config, setConfig] = useState<ConfigResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const [isSearchMode, setIsSearchMode] = useState(true);
  const [selectedIdx, setSelectedIdx] = useState(0);
  const [scrollOffset, setScrollOffset] = useState(0);

  // Inline editor for managedEnum rows: Enter opens it on the selected row,
  // Enter saves through the row's onChange, Esc closes settings unsaved.
  const [editing, setEditing] = useState<{ id: string; buffer: string } | null>(null);

  const changeSummaryRef = useRef<string[]>([]);
  const isDirtyRef = useRef(false);

  // Load config
  useEffect(() => {
    setLoading(true);
    setError(null);
    backend
      .call<ConfigResponse>("config.get")
      .then((result) => {
        setConfig(result);
        isDirtyRef.current = false;
        changeSummaryRef.current = [];
      })
      .catch((err: unknown) => {
        setError((err as Error).message);
      })
      .finally(() => {
        setLoading(false);
      });
  }, [backend]);

  // ─── Search input hook ───────────────────────────────────────────────────

  const searchInput = useSearchInput({
    isActive: isSearchMode,
    onExitUp: () => setIsSearchMode(false),
    onCancel: () => {},
    backspaceExitsOnEmpty: false,
  });

  // ─── Persist helpers ─────────────────────────────────────────────────────

  const persistBoolean = useCallback(
    (path: string[], label: string, currentVal: boolean) => {
      return (v: boolean) => {
        isDirtyRef.current = true;
        changeSummaryRef.current.push(`${label}: ${currentVal} → ${v}`);
        setConfig((prev) => {
          if (!prev) return prev;
          const next = structuredClone(prev);
          if (isRecord(next)) setNested(next, path, v);
          return next;
        });
        backend
          .call("config.update", { patch: buildPatch(path, v) })
          .catch((err: unknown) => {
            log.error("config.update (persistBool) failed:", err);
            // Rollback on failure
            setConfig((prev) => {
              if (!prev) return prev;
              const next = structuredClone(prev);
              if (isRecord(next)) setNested(next, path, currentVal);
              return next;
            });
          });
      };
    },
    [backend],
  );

  const persistString = useCallback(
    (path: string[], label: string, currentVal: string) => {
      return (v: string) => {
        isDirtyRef.current = true;
        changeSummaryRef.current.push(`${label}: ${currentVal} → ${v}`);
        setConfig((prev) => {
          if (!prev) return prev;
          const next = structuredClone(prev);
          if (isRecord(next)) setNested(next, path, v);
          return next;
        });
        backend
          .call("config.update", { patch: buildPatch(path, v) })
          .catch((err: unknown) => {
            log.error("config.update (persistString) failed:", err);
            setConfig((prev) => {
              if (!prev) return prev;
              const next = structuredClone(prev);
              if (isRecord(next)) setNested(next, path, currentVal);
              return next;
            });
          });
      };
    },
    [backend],
  );

  // Whole-number settings shown as an enum of presets; the current value is
  // always one of the choices, and the patch sends a number.
  const persistNumber = useCallback(
    (path: string[], label: string, currentVal: number) => {
      return (v: string) => {
        const n = parseInt(v, 10);
        if (!Number.isFinite(n) || n < 0) return;
        isDirtyRef.current = true;
        changeSummaryRef.current.push(`${label}: ${currentVal} → ${n}`);
        setConfig((prev) => {
          if (!prev) return prev;
          const next = structuredClone(prev);
          if (isRecord(next)) setNested(next, path, n);
          return next;
        });
        backend
          .call("config.update", { patch: buildPatch(path, n) })
          .catch((err: unknown) => {
            log.error("config.update (persistNumber) failed:", err);
            setConfig((prev) => {
              if (!prev) return prev;
              const next = structuredClone(prev);
              if (isRecord(next)) setNested(next, path, currentVal);
              return next;
            });
          });
      };
    },
    [backend],
  );

  // ─── Build settings list from config ─────────────────────────────────────

  const allSettings = useMemo<Setting[]>(() => {
    if (!config) return [];
    const agent = config.agent;
    const ui = config.ui;
    const thinking: ConfigResponse["thinking"] = config.thinking ?? { level: "off", budget_tokens: 0 };
    const security = config.security ?? {};
    const session = config.session ?? {};
    const gitSnapshots = config.git_snapshots ?? {};
    const autocommit = config.autocommit ?? {};
    const deployHours = config.deploy_hours ?? {};
    const loopDetection = config.loop_detection ?? {};
    const cost = config.cost ?? {};
    const compaction = config.compaction ?? {};

    const settings: Setting[] = [
      {
        id: "agent.default_provider",
        hint: "provider name",
        label: "Default provider",
        type: "managedEnum" as const,
        value: agent.default_provider ?? "",
        onChange: persistString(
          ["agent", "default_provider"],
          "Default provider",
          agent.default_provider ?? "",
        ),
      },
      {
        id: "agent.default_model",
        hint: "model id",
        label: "Default model",
        type: "managedEnum" as const,
        value: agent.default_model ?? "",
        onChange: persistString(
          ["agent", "default_model"],
          "Default model",
          agent.default_model ?? "",
        ),
      },
      {
        id: "agent.max_output_tokens",
        hint: "number, or unlimited",
        label: "Max output tokens",
        type: "managedEnum" as const,
        value:
          agent.max_output_tokens != null
            ? String(agent.max_output_tokens)
            : "unlimited",
        onChange: (v: string) => {
          const numVal: number | null =
            v.trim() === "" || v.trim() === "unlimited" ? null : parseInt(v, 10);
          if (numVal !== null && (!Number.isFinite(numVal) || numVal < 0)) return;
          isDirtyRef.current = true;
          changeSummaryRef.current.push(
            `Max output tokens: ${agent.max_output_tokens ?? "unlimited"} → ${v}`,
          );
          setConfig((prev) => {
            if (!prev) return prev;
            const next = structuredClone(prev);
            if (isRecord(next))
              setNested(next, ["agent", "max_output_tokens"], numVal);
            return next;
          });
          backend
            .call("config.update", {
              patch: buildPatch(["agent", "max_output_tokens"], numVal),
            })
            .catch((err: unknown) => {
              log.error("config.update (max_output_tokens) failed:", err);
              setConfig((prev) => {
                if (!prev) return prev;
                const next = structuredClone(prev);
                if (isRecord(next))
                  setNested(
                    next,
                    ["agent", "max_output_tokens"],
                    agent.max_output_tokens,
                  );
                return next;
              });
            });
        },
      },
      {
        id: "agent.spec_driven",
        label: "Spec driven",
        type: "boolean" as const,
        value: agent.spec_driven ?? false,
        onChange: persistBoolean(
          ["agent", "spec_driven"],
          "Spec driven",
          agent.spec_driven ?? false,
        ),
      },
      {
        id: "thinking.level",
        label: "Thinking level",
        type: "enum" as const,
        value: thinking.level ?? "off",
        options: ["off", "minimal", "low", "medium", "high", "x-high"],
        onChange: persistString(
          ["thinking", "level"],
          "Thinking level",
          thinking.level ?? "off",
        ),
      },
      {
        id: "thinking.budget_tokens",
        label: "Thinking budget",
        type: "managedEnum" as const,
        hint: "tokens (1024 or more), or default",
        value:
          thinking.budget_tokens_override != null
            ? `${thinking.budget_tokens_override} tokens`
            : `default (${thinking.level_budget_tokens ?? thinking.budget_tokens ?? 0} tokens)`,
        onChange: (v: string) => {
          const trimmed = v.trim().toLowerCase();
          const numVal: number | null =
            trimmed === "" || trimmed.startsWith("default")
              ? null
              : parseInt(trimmed, 10);
          if (numVal !== null && (!Number.isFinite(numVal) || numVal < 0)) return;
          const prevVal = thinking.budget_tokens_override ?? null;
          isDirtyRef.current = true;
          changeSummaryRef.current.push(
            `Thinking budget: ${prevVal ?? "default"} → ${numVal ?? "default"}`,
          );
          setConfig((prev) => {
            if (!prev) return prev;
            const next = structuredClone(prev);
            if (isRecord(next))
              setNested(next, ["thinking", "budget_tokens_override"], numVal);
            return next;
          });
          backend
            .call<ConfigResponse>("config.update", {
              patch: buildPatch(["thinking", "budget_tokens"], numVal),
            })
            .then((res) => {
              if (res && isRecord(res) && res.thinking) setConfig(res);
            })
            .catch((err: unknown) => {
              log.error("config.update (thinking.budget_tokens) failed:", err);
              setConfig((prev) => {
                if (!prev) return prev;
                const next = structuredClone(prev);
                if (isRecord(next))
                  setNested(next, ["thinking", "budget_tokens_override"], prevVal);
                return next;
              });
            });
        },
      },
      {
        id: "ui.animations",
        label: "Animations",
        type: "boolean" as const,
        value: ui.animations ?? true,
        onChange: persistBoolean(
          ["ui", "animations"],
          "Animations",
          ui.animations ?? true,
        ),
      },
      {
        id: "security.autonomy_level",
        label: "Autonomy level",
        type: "enum" as const,
        value: security.autonomy_level ?? "supervised",
        options: AUTONOMY_LEVELS,
        optionLabels: AUTONOMY_LABELS,
        onChange: persistString(
          ["security", "autonomy_level"],
          "Autonomy level",
          security.autonomy_level ?? "supervised",
        ),
      },
      // Only a live probe may unlock the toggle: a stale server value of
      // sandbox_enabled must not make the UI claim isolation is running.
      // Otherwise the row says why (config.update refuses it too).
      security.sandbox_available
        ? {
            id: "security.sandbox_enabled",
            label: "Execution sandbox (Docker: shell and pty_shell)",
            type: "boolean" as const,
            value: security.sandbox_enabled ?? false,
            onChange: persistBoolean(
              ["security", "sandbox_enabled"],
              "Execution sandbox",
              security.sandbox_enabled ?? false,
            ),
          }
        : {
            id: "security.sandbox_enabled",
            label: "Execution sandbox",
            type: "text" as const,
            value:
              security.sandbox_reason || "Unavailable — tools run on the host",
          },
      {
        id: "deploy_hours.enabled",
        label: `Deploy-hours wall${deployHours.active_window ? ` — active now: ${deployHours.active_window}` : ""} (${deployHours.summary || `risky calls in the configured windows ${deployHours.action === "block" ? "are blocked" : "need approval"}`})`,
        type: "boolean" as const,
        value: deployHours.enabled ?? true,
        onChange: persistBoolean(
          ["deploy_hours", "enabled"],
          "Deploy-hours wall",
          deployHours.enabled ?? true,
        ),
      },
      {
        id: "loop_detection.enabled",
        label: `Loop detection (${loopDetection.action === "stop" ? "stops" : "steers"} an agent that repeats itself)`,
        type: "boolean" as const,
        value: loopDetection.enabled ?? true,
        onChange: persistBoolean(
          ["loop_detection", "enabled"],
          "Loop detection",
          loopDetection.enabled ?? true,
        ),
      },
      {
        id: "security.bash_validators",
        label: "Shell command validators",
        type: "boolean" as const,
        value: security.bash_validators ?? true,
        onChange: persistBoolean(
          ["security", "bash_validators"],
          "Shell command validators",
          security.bash_validators ?? true,
        ),
      },
      {
        id: "session.max_sessions",
        label: "Keep at most (sessions)",
        type: "enum" as const,
        value: String(session.max_sessions ?? 0),
        options: Array.from(
          new Set([0, 50, 100, 250, 500, 1000, session.max_sessions ?? 0]),
        )
          .sort((a, b) => a - b)
          .map(String),
        optionLabels: { "0": "all (no limit)" },
        onChange: persistNumber(
          ["session", "max_sessions"],
          "Keep at most (sessions)",
          session.max_sessions ?? 0,
        ),
      },
      {
        id: "session.archive_dir",
        label: "Pruned sessions archive",
        type: "text" as const,
        value:
          (session.archive_dir || "not set") +
          (session.retention?.last_error
            ? ` — last pass failed: ${session.retention.last_error}`
            : session.retention?.last_run
              ? ` — last pass archived ${session.retention.last_archived ?? 0}`
              : ""),
      },
      {
        id: "session.auto_title",
        label: "Auto title sessions",
        type: "boolean" as const,
        value: session.auto_title ?? true,
        onChange: persistBoolean(
          ["session", "auto_title"],
          "Auto title sessions",
          session.auto_title ?? true,
        ),
      },
      {
        id: "git_snapshots.enabled",
        label: "Git snapshots before file changes",
        type: "boolean" as const,
        value: gitSnapshots.enabled ?? true,
        onChange: persistBoolean(
          ["git_snapshots", "enabled"],
          "Git snapshots before file changes",
          gitSnapshots.enabled ?? true,
        ),
      },
      ...(
        [
          ["test_pass", "Autocommit when tests pass"],
          ["build_green", "Autocommit when the build is green"],
          ["lint_clean", "Autocommit when lint is clean"],
          ["patch_applied", "Autocommit after a verified patch"],
        ] as const
      ).map(([key, label]) => ({
        id: `autocommit.${key}`,
        label,
        type: "boolean" as const,
        value: autocommit[key] ?? false,
        onChange: persistBoolean(["autocommit", key], label, autocommit[key] ?? false),
      })),
      {
        id: "cost.daily_limit",
        hint: "dollars, or none",
        label: "Daily cost limit",
        type: "managedEnum" as const,
        value: cost.daily_limit != null ? `$${cost.daily_limit}` : "none",
        onChange: (v: string) => {
          const t = v.trim();
          const numVal: number | null =
            t === "" || t === "none" ? null : parseFloat(t.replace(/^\$/, ""));
          if (numVal !== null && (!Number.isFinite(numVal) || numVal < 0)) return;
          isDirtyRef.current = true;
          changeSummaryRef.current.push(
            `Daily cost limit: ${cost.daily_limit != null ? `$${cost.daily_limit}` : "none"} → ${v}`,
          );
          setConfig((prev) => {
            if (!prev) return prev;
            const next = structuredClone(prev);
            if (isRecord(next))
              setNested(next, ["cost", "daily_limit"], numVal);
            return next;
          });
          backend
            .call("config.update", {
              patch: buildPatch(["cost", "daily_limit"], numVal),
            })
            .catch((err: unknown) => {
              log.error("config.update (daily_limit) failed:", err);
              setConfig((prev) => {
                if (!prev) return prev;
                const next = structuredClone(prev);
                if (isRecord(next))
                  setNested(next, ["cost", "daily_limit"], cost.daily_limit);
                return next;
              });
            });
        },
      },
      {
        id: "compaction.soft_trigger",
        hint: "percent 0-100, or off",
        label: "Compaction soft trigger",
        type: "managedEnum" as const,
        value:
          compaction.soft_trigger != null
            ? `${compaction.soft_trigger}%`
            : "off",
        onChange: (v: string) => {
          const numVal: number =
            v.trim() === "" || v.trim() === "off" ? 0 : parseInt(v, 10);
          if (!Number.isFinite(numVal) || numVal < 0 || numVal > 100) return;
          isDirtyRef.current = true;
          changeSummaryRef.current.push(
            `Compaction soft trigger: ${compaction.soft_trigger ?? 0}% → ${v}`,
          );
          setConfig((prev) => {
            if (!prev) return prev;
            const next = structuredClone(prev);
            if (isRecord(next))
              setNested(next, ["compaction", "soft_trigger"], numVal);
            return next;
          });
          backend
            .call("config.update", {
              patch: buildPatch(["compaction", "soft_trigger"], numVal),
            })
            .catch((err: unknown) => {
              log.error("config.update (compaction.soft_trigger) failed:", err);
              setConfig((prev) => {
                if (!prev) return prev;
                const next = structuredClone(prev);
                if (isRecord(next))
                  setNested(
                    next,
                    ["compaction", "soft_trigger"],
                    compaction.soft_trigger,
                  );
                return next;
              });
            });
        },
      },
      {
        id: "compaction.hard_trigger",
        hint: "percent 0-100, or off",
        label: "Compaction hard trigger",
        type: "managedEnum" as const,
        value:
          compaction.hard_trigger != null
            ? `${compaction.hard_trigger}%`
            : "off",
        onChange: (v: string) => {
          const numVal: number =
            v.trim() === "" || v.trim() === "off" ? 0 : parseInt(v, 10);
          if (!Number.isFinite(numVal) || numVal < 0 || numVal > 100) return;
          isDirtyRef.current = true;
          changeSummaryRef.current.push(
            `Compaction hard trigger: ${compaction.hard_trigger ?? 0}% → ${v}`,
          );
          setConfig((prev) => {
            if (!prev) return prev;
            const next = structuredClone(prev);
            if (isRecord(next))
              setNested(next, ["compaction", "hard_trigger"], numVal);
            return next;
          });
          backend
            .call("config.update", {
              patch: buildPatch(["compaction", "hard_trigger"], numVal),
            })
            .catch((err: unknown) => {
              log.error("config.update (compaction.hard_trigger) failed:", err);
              setConfig((prev) => {
                if (!prev) return prev;
                const next = structuredClone(prev);
                if (isRecord(next))
                  setNested(
                    next,
                    ["compaction", "hard_trigger"],
                    compaction.hard_trigger,
                  );
                return next;
              });
            });
        },
      },
    ];

    return settings;
  }, [config, backend, persistBoolean, persistString, persistNumber]);

  // ─── Filter settings ────────────────────────────────────────────────────

  const filtered = useMemo(() => {
    // The query keeps filtering after ↓ leaves the search box for the list:
    // dropping it here would silently reselect the first row of the full list.
    const q = searchInput.query;
    if (q.length === 0) {
      return allSettings.map((s) => ({
        setting: s,
        score: 1,
        indices: [] as number[],
      }));
    }

    return allSettings
      .map((s) => {
        const idMatch = fuzzyMatch(q, s.id);
        const labelMatch = fuzzyMatch(q, s.label);
        const best = idMatch.score >= labelMatch.score ? idMatch : labelMatch;
        return { setting: s, score: best.score, indices: best.indices };
      })
      .filter((r) => r.score >= 0)
      .sort((a, b) => b.score - a.score);
  }, [allSettings, searchInput.query, isSearchMode]);

  // ─── Scroll/pagination ──────────────────────────────────────────────────

  const maxVisible = Math.max(3, contentHeight - 4);
  const visibleStart = scrollOffset;
  const visibleEnd = scrollOffset + maxVisible;
  const visibleItems = filtered.slice(visibleStart, visibleEnd);

  useEffect(() => {
    if (selectedIdx < scrollOffset) {
      setScrollOffset(selectedIdx);
    } else if (selectedIdx >= scrollOffset + maxVisible) {
      setScrollOffset(Math.max(0, selectedIdx - maxVisible + 1));
    }
  }, [selectedIdx, scrollOffset, maxVisible]);

  useEffect(() => {
    setSelectedIdx(0);
    setScrollOffset(0);
  }, [searchInput.query]);

  // ─── Keyboard handling ──────────────────────────────────────────────────

  useInput((input, key) => {
    if (!isFocused) return;

    if (editing) {
      if (key.return) {
        const target = allSettings.find((s) => s.id === editing.id);
        setEditing(null);
        // An empty buffer cancels; type "none"/"unlimited"/"off"/"default"
        // to clear a value.
        const value = editing.buffer.trim();
        if (target && target.type === "managedEnum" && value !== "") target.onChange(value);
        return;
      }
      if (key.backspace || key.delete) {
        setEditing({ ...editing, buffer: editing.buffer.slice(0, -1) });
        return;
      }
      if (input && !key.ctrl && !key.meta && !key.upArrow && !key.downArrow) {
        setEditing({ ...editing, buffer: editing.buffer + input });
      }
      return;
    }

    // Printable chars in list mode → enter search mode. A chunk can carry more
    // than one character (a paste, or a harness writing a whole word at once),
    // so take the whole printable run rather than only single keystrokes.
    if (!isSearchMode && input && !key.ctrl && !key.meta && input >= " " && input !== "/" && !/[\x00-\x1f\x7f]/.test(input)) {
      setIsSearchMode(true);
      searchInput.setQuery(input);
      return;
    }

    // "/" in list mode → enter search mode
    if (!isSearchMode && input === "/") {
      setIsSearchMode(true);
      return;
    }

    if (isSearchMode) {
      const result = searchInput.handleKeyDown(input, key);
      if (result?.handled) {
        return;
      }
      if (key.downArrow) {
        setIsSearchMode(false);
        return;
      }
      if (key.return) {
        setIsSearchMode(false);
        return;
      }
      // searchInput handles single keys; a multi-character chunk (a paste, or
      // a harness writing a whole word) is appended here instead of dropped.
      if (input && input.length > 1 && !key.ctrl && !key.meta && !/[\x00-\x1f\x7f]/.test(input)) {
        searchInput.setQuery(searchInput.query + input);
        return;
      }
      return;
    }

    // ─── List mode ──────────────────────────────────────────────────────

    if (key.upArrow) {
      if (selectedIdx === 0) {
        setIsSearchMode(true);
      } else {
        setSelectedIdx((prev) => Math.max(0, prev - 1));
      }
      return;
    }

    if (key.downArrow) {
      setSelectedIdx((prev) => Math.min(filtered.length - 1, prev + 1));
      return;
    }

    if (key.return) {
      const selected = filtered[selectedIdx];
      if (!selected) return;
      const s = selected.setting;

      if (s.type === "managedEnum") {
        setEditing({ id: s.id, buffer: "" });
      } else if (s.type === "boolean") {
        s.onChange(!s.value);
      } else if (s.type === "enum") {
        const idx = s.options.indexOf(s.value);
        const next = s.options[(idx + 1) % s.options.length];
        if (next) s.onChange(next);
      }
      return;
    }

    // Space toggles booleans
    if (input === " ") {
      const selected = filtered[selectedIdx];
      if (!selected || selected.setting.type !== "boolean") return;
      selected.setting.onChange(!selected.setting.value);
      return;
    }

    // ←/→ cycles enum values
    if (key.leftArrow || key.rightArrow) {
      const selected = filtered[selectedIdx];
      if (!selected || selected.setting.type !== "enum") return;
      const s = selected.setting;
      const idx = s.options.indexOf(s.value);
      const next = key.rightArrow
        ? s.options[(idx + 1) % s.options.length]
        : s.options[(idx - 1 + s.options.length) % s.options.length];
      if (next) s.onChange(next);
      return;
    }
  });

  // ─── Render helper for setting rows ─────────────────────────────────────

  const renderSetting = (
    setting: Setting,
    isSelected: boolean,
    matchIndices: number[],
  ): React.JSX.Element => {
    const indent = "  ";

    const renderValue = (): React.JSX.Element => {
      if (setting.type === "boolean") {
        return (
          <Text color={setting.value ? "green" : "red"}>
            {setting.value ? "✓ on" : "✗ off"}
          </Text>
        );
      }
      if (setting.type === "enum") {
        return (
          <Box>
            <Text dimColor>{"◂ "}</Text>
            <Text>{setting.optionLabels?.[setting.value] ?? setting.value}</Text>
            <Text dimColor>{" ▸"}</Text>
          </Box>
        );
      }
      if (setting.type === "text") {
        return <Text dimColor>{setting.value}</Text>;
      }
      // managedEnum
      if (editing && editing.id === setting.id) {
        return (
          <Box>
            <Text color="cyan">{editing.buffer}</Text>
            <Text color="cyan">▌</Text>
            <Text dimColor>{` (${setting.hint ?? "value"} · Enter save)`}</Text>
          </Box>
        );
      }
      return (
        <Box>
          <Text>{setting.value}</Text>
          <Text dimColor>{" ▸"}</Text>
        </Box>
      );
    };

    return (
      <Box key={setting.id} paddingX={1}>
        <Text color={isSelected ? "cyan" : undefined}>
          {isSelected ? "▸ " : indent}
        </Text>
        <Box flexGrow={1}>
          <Text color={isSelected ? "white" : undefined} bold={isSelected}>
            {matchIndices.length > 0
              ? highlightText(theme, setting.label, matchIndices)
              : setting.label}
          </Text>
        </Box>
        <Text dimColor> </Text>
        {renderValue()}
      </Box>
    );
  };

  // ─── Footer ─────────────────────────────────────────────────────────────

  const footer = isSearchMode ? (
    <Box paddingX={1} marginTop={0}>
      <Text dimColor>type to filter · ↓ to list · Esc to close</Text>
    </Box>
  ) : (
    <Box paddingX={1} marginTop={0}>
      <Text dimColor>
        ↑↓ navigate · Space toggle · ←→ cycle · / search · Enter edit · Esc
        close
      </Text>
    </Box>
  );

  // ─── Render ─────────────────────────────────────────────────────────────

  if (loading) {
    return (
      <Box flexDirection="column" paddingX={1}>
        <Box marginBottom={1}>
          <Text color={theme.warning}>Loading configuration...</Text>
        </Box>
      </Box>
    );
  }

  if (error) {
    return (
      <Box flexDirection="column" paddingX={1}>
        <Box marginBottom={1}>
          <Text color={theme.error}>Error: {error}</Text>
        </Box>
      </Box>
    );
  }

  return (
    <Box flexDirection="column" width="100%">
      {/* Search box */}
      <Box marginBottom={1} paddingX={1}>
        <SearchBox
          query={searchInput.query}
          placeholder={
            isSearchMode ? "Search settings..." : "Press / to search..."
          }
          isFocused={isSearchMode}
          isTerminalFocused={isFocused}
          cursorOffset={searchInput.cursorOffset}
          borderless
        />
      </Box>

      {/* Scroll indicator above */}
      {!isSearchMode && visibleStart > 0 && (
        <Box paddingX={1}>
          <Text dimColor>↑ {visibleStart} more above</Text>
        </Box>
      )}

      {/* Settings list */}
      <Box flexDirection="column">
        {!isSearchMode && filtered.length === 0 && (
          <Box paddingX={1}>
            <Text dimColor>No matching settings</Text>
          </Box>
        )}
        {visibleItems.map((item, i) =>
          renderSetting(
            item.setting,
            !isSearchMode && visibleStart + i === selectedIdx,
            isSearchMode ? item.indices : [],
          ),
        )}
      </Box>

      {/* Scroll indicator below */}
      {!isSearchMode && visibleEnd < filtered.length && (
        <Box paddingX={1}>
          <Text dimColor>↓ {filtered.length - visibleEnd} more below</Text>
        </Box>
      )}

      {/* Footer */}
      {footer}
    </Box>
  );
}

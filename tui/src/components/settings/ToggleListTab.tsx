import React, { useCallback, useEffect, useState } from "react";
import { Box, Text, useFocus, useInput } from "ink";
import type { BackendClient } from "../../backend/client.ts";
import { useTheme } from "../../hooks/use-theme.ts";

/** One row of a toggle list: a flag or an extension. */
export interface ToggleRow {
  key: string;
  label: string;
  detail: string;
  enabled: boolean;
  /** When false the row is shown but Space does nothing; reason says why. */
  canToggle: boolean;
  reason?: string;
}

interface ToggleListTabProps {
  title: string;
  empty: string;
  load: () => Promise<ToggleRow[]>;
  toggle: (row: ToggleRow, enabled: boolean) => Promise<string | void>;
  contentHeight: number;
}

/**
 * A list of on/off rows loaded from the backend. ↑↓ move, Space toggles,
 * r reloads. Used by the Features (features.list/features.set) and
 * Extensions (extensions.list/extensions.toggle) settings tabs.
 */
export function ToggleListTab({
  title,
  empty,
  load,
  toggle,
  contentHeight,
}: ToggleListTabProps): React.JSX.Element {
  const { theme } = useTheme();
  // Ink 6 only marks a pane focused when something focuses it; the settings
  // pane is the active surface, so it claims focus itself.
  const { isFocused } = useFocus({ isActive: true, autoFocus: true });
  const [rows, setRows] = useState<ToggleRow[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [selected, setSelected] = useState(0);
  const [busy, setBusy] = useState(false);

  const reload = useCallback(() => {
    setError(null);
    load()
      .then((next) => {
        setRows(next);
        setSelected((i) => Math.min(i, Math.max(0, next.length - 1)));
      })
      .catch((err: unknown) => setError((err as Error).message));
  }, [load]);

  useEffect(() => {
    reload();
  }, [reload]);

  useInput((input, key) => {
    if (!isFocused || !rows || busy) return;
    if (key.upArrow) {
      setSelected((i) => Math.max(0, i - 1));
      return;
    }
    if (key.downArrow) {
      setSelected((i) => Math.min(rows.length - 1, i + 1));
      return;
    }
    if (input === "r") {
      reload();
      return;
    }
    if (input === " " || key.return) {
      const row = rows[selected];
      if (!row) return;
      if (!row.canToggle) {
        setNotice(row.reason || `${row.label} cannot be switched here.`);
        return;
      }
      setBusy(true);
      setNotice(null);
      toggle(row, !row.enabled)
        .then((message) => {
          setNotice(message || `${row.label}: ${row.enabled ? "off" : "on"}`);
          reload();
        })
        .catch((err: unknown) => setNotice(`${row.label}: ${(err as Error).message}`))
        .finally(() => setBusy(false));
    }
  });

  const maxVisible = Math.max(3, contentHeight - 4);
  const start = Math.max(0, Math.min(selected - Math.floor(maxVisible / 2), (rows?.length ?? 0) - maxVisible));
  const visible = (rows ?? []).slice(start, start + maxVisible);

  return (
    <Box flexDirection="column" paddingX={1}>
      <Text bold>{title}</Text>
      {error && <Text color={theme.error}>Error: {error}</Text>}
      {!error && rows === null && <Text dimColor>Loading...</Text>}
      {!error && rows !== null && rows.length === 0 && <Text dimColor>{empty}</Text>}
      {visible.map((row, i) => {
        const isSel = start + i === selected;
        return (
          <Box key={row.key}>
            <Text color={isSel ? "cyan" : undefined}>{isSel ? "▸ " : "  "}</Text>
            <Text color={row.enabled ? "green" : "red"}>{row.enabled ? "✓ on " : "✗ off"}</Text>
            <Text bold={isSel}> {row.label}</Text>
            {row.detail ? <Text dimColor> — {row.detail}</Text> : null}
            {!row.canToggle ? <Text dimColor> (fixed)</Text> : null}
          </Box>
        );
      })}
      {notice && <Text color={theme.warning}>{notice}</Text>}
      <Text dimColor>↑↓ move · Space toggle · r reload · ←→ tabs · Esc close</Text>
    </Box>
  );
}

interface FeatureFlag {
  name: string;
  enabled: boolean;
  default: boolean;
  percent?: number;
  tags?: Record<string, string>;
}

/** Settings → Features: runtime feature flags (features.list / features.set). */
export function FeaturesTab({
  backend,
  contentHeight,
}: {
  backend: BackendClient;
  contentHeight: number;
}): React.JSX.Element {
  const load = useCallback(
    () =>
      backend.call<{ flags: FeatureFlag[] }>("features.list").then((r) =>
        (r.flags ?? []).map((f) => ({
          key: f.name,
          label: f.name,
          detail: f.tags?.description ?? (f.percent ? `${f.percent}% rollout` : ""),
          enabled: f.enabled,
          canToggle: true,
        })),
      ),
    [backend],
  );
  const toggle = useCallback(
    (row: ToggleRow, enabled: boolean) =>
      backend
        .call<{ persisted: boolean }>("features.set", { name: row.key, enabled })
        .then((r) =>
          r.persisted
            ? `${row.label}: ${enabled ? "on" : "off"} (saved to features.toml)`
            : `${row.label}: ${enabled ? "on" : "off"} for this backend only (no features.toml path)`,
        ),
    [backend],
  );
  return (
    <ToggleListTab
      title="Feature flags"
      empty="No feature flags registered."
      load={load}
      toggle={toggle}
      contentHeight={contentHeight}
    />
  );
}

interface ExtensionItem {
  kind: string;
  id: string;
  name: string;
  description: string;
  source: string;
  enabled: boolean;
  can_toggle: boolean;
  unsupported_reason?: string;
}

/** Settings → Extensions: skills, MCP servers, plugins (extensions.list / extensions.toggle). */
export function ExtensionsTab({
  backend,
  contentHeight,
}: {
  backend: BackendClient;
  contentHeight: number;
}): React.JSX.Element {
  const load = useCallback(
    () =>
      backend.call<{ extensions: ExtensionItem[] }>("extensions.list").then((r) =>
        (r.extensions ?? []).map((e) => ({
          key: `${e.kind}:${e.id}`,
          label: `${e.kind}/${e.name || e.id}`,
          detail: e.description || e.source,
          enabled: e.enabled,
          canToggle: e.can_toggle,
          reason: e.unsupported_reason,
        })),
      ),
    [backend],
  );
  const toggle = useCallback(
    (row: ToggleRow, enabled: boolean) => {
      const at = row.key.indexOf(":");
      return backend
        .call("extensions.toggle", { kind: row.key.slice(0, at), id: row.key.slice(at + 1), enabled })
        .then(() => `${row.label}: ${enabled ? "enabled" : "disabled"}`);
    },
    [backend],
  );
  return (
    <ToggleListTab
      title="Extensions"
      empty="No skills, MCP servers or plugins found."
      load={load}
      toggle={toggle}
      contentHeight={contentHeight}
    />
  );
}

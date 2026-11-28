/**
 * Draft stash for the terminal app: /stash <text>, /stash list, /stash pop [n]
 * and Ctrl+S. Drafts live in the backend's stash.json (stash.* RPCs), shared
 * with the desktop app. /stash never reaches the agent.
 */

export type StashCommand =
  | { action: "save"; text: string }
  | { action: "list" }
  | { action: "pop"; index: number }
  | { error: string };

export interface StashEntry {
  id: string;
  text: string;
  saved_at: string;
}

export interface StashCaller {
  call<T = unknown>(method: string, params?: unknown): Promise<T>;
}

export interface StashOutcome {
  /** Text for a system message in the chat. */
  message: string;
  /** Draft to put back in the input box (pop). */
  restore?: string;
}

/** Parses a /stash command; null when text is not one. */
export function parseStashCommand(text: string): StashCommand | null {
  const match = /^\/stash(?:\s+([\s\S]*))?$/i.exec(text.trim());
  if (!match) return null;
  const rest = (match[1] ?? "").trim();
  const word = (rest.split(/\s+/)[0] ?? "").toLowerCase();
  if (!rest) return { error: "Write the draft after /stash, or press Ctrl+S to stash what is in the input box." };
  if (word === "list" && rest.length === 4) return { action: "list" };
  if (word === "pop") {
    const arg = rest.slice(3).trim();
    if (!arg) return { action: "pop", index: 0 };
    if (!/^\d{1,3}$/.test(arg)) return { error: "Use /stash pop or /stash pop <number from /stash list>." };
    return { action: "pop", index: Number(arg) };
  }
  return { action: "save", text: rest };
}

function preview(text: string): string {
  const flat = text.replace(/\s+/g, " ").trim();
  return flat.length > 80 ? flat.slice(0, 77) + "…" : flat;
}

/** Renders the stash list as a chat message. */
export function formatStashList(entries: StashEntry[]): string {
  if (entries.length === 0) return "📥 The stash is empty. Press Ctrl+S in the input box or use /stash <text>.";
  const lines = entries.map((entry, index) => `${index}. ${preview(entry.text)}  _${entry.saved_at.replace("T", " ").slice(0, 16)}_`);
  return `📥 **Stashed drafts** (${entries.length}):\n${lines.join("\n")}\n\n/stash pop [n] puts one back in the input box.`;
}

/** Saves a draft; returns the chat message. */
export async function stashSave(backend: StashCaller, text: string): Promise<StashOutcome> {
  const result = await backend.call<{ count?: number; dropped?: number }>("stash.save", { text });
  const dropped = result?.dropped ? `; ${result.dropped} oldest dropped` : "";
  return { message: `📥 Draft stashed (${result?.count ?? 1} in the stash${dropped}). /stash pop brings it back.` };
}

/** Runs a parsed /stash command against the backend. */
export async function runStashCommand(backend: StashCaller, command: StashCommand): Promise<StashOutcome> {
  if ("error" in command) return { message: `⚠️ ${command.error}` };
  if (command.action === "save") return stashSave(backend, command.text);
  const listed = await backend.call<{ entries?: StashEntry[] }>("stash.list", {});
  const entries = Array.isArray(listed?.entries) ? listed.entries : [];
  if (command.action === "list") return { message: formatStashList(entries) };
  const entry = entries[command.index];
  if (!entry) {
    return { message: entries.length ? `⚠️ There is no draft ${command.index}; /stash list shows ${entries.length}.` : "⚠️ The stash is empty." };
  }
  const popped = await backend.call<{ entry?: StashEntry }>("stash.pop", { id: entry.id });
  const text = popped?.entry?.text ?? entry.text;
  return { message: `📤 Draft ${command.index} is back in the input box and removed from the stash.`, restore: text };
}

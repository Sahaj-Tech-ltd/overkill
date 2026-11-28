import type { Command } from "./types.ts";
import type { CommandContext } from "./registry.ts";
import { log } from "../logger.ts";

/**
 * All built-in Overkill commands.
 * Each function receives the app context so closures capture current state.
 */
export function allCommands(ctx: CommandContext): Command[] {
  return [
    {
      id: "dashboard",
      title: "Dashboard",
      description: "Show live dashboard (goal, plan, budget)",
      keybind: "Ctrl+G",
      action: () => ctx.open("dashboard"),
    },
    {
      id: "switch-model",
      title: "Switch Model",
      description: "Change the active AI model",
      action: () => ctx.open("model-switcher"),
    },
    {
      id: "new-session",
      title: "New Session",
      description: "Create a new chat session",
      action: () => ctx.open("session-manager"),
    },
    {
      id: "switch-session",
      title: "Switch Session",
      description: "Switch to a different session",
      action: () => ctx.open("session-manager"),
    },
    {
      id: "settings",
      title: "Settings",
      description: "Open settings panel",
      keybind: "Ctrl+,",
      action: () => ctx.open("settings"),
    },
    {
      id: "help",
      title: "Keyboard Shortcuts",
      description: "Show all keyboard shortcuts",
      keybind: "Ctrl+?",
      action: () => ctx.open("help"),
    },
    {
      id: "quit",
      title: "Quit",
      description: "Exit Overkill",
      keybind: "Ctrl+C",
      action: () => ctx.exit(),
    },
    {
      id: "estop",
      title: "Emergency Stop",
      description: "Halt all running agent loops immediately",
      action: () => {
        ctx.backend.estop?.();
        ctx.exit();
      },
    },
    {
      id: "steer",
      title: "Steer Agent...",
      description: "Inject guidance into a running agent mid-task",
      action: () => ctx.open("steer"),
    },
    {
      id: "fork",
      title: "Fork Session",
      description: "Create a branch from this session to explore alternatives",
      action: () => {
        const forkName = `forked-${Date.now()}`;
        ctx.backend.fork(ctx.sessionId, forkName).catch((err: unknown) => {
          log.error("Fork failed:", err);
        });
      },
    },
    {
      id: "undo",
      title: "Undo Last Exchange",
      description: "Remove the last agent response and your message",
      action: () => ctx.undoLastExchange(),
    },
    {
      id: "retry",
      title: "Retry Last Message",
      description: "Resend your last message to the agent",
      action: () => ctx.retryLastMessage(),
    },
    {
      id: "btw",
      title: "Ask a Side Question (/btw)",
      description: "Read-only side question with this chat's context; not added to the history",
      argumentHint: "<question>",
      action: () => ctx.open("btw"),
    },
    {
      id: "btw-promote",
      title: "Promote Side Answer (/btw promote)",
      description: "Add the last side question and answer to this chat",
      action: () => ctx.sendMessage?.("/btw promote"),
    },
    {
      id: "btw-drop",
      title: "Discard Side Answer (/btw drop)",
      description: "Forget the last side answer",
      action: () => ctx.sendMessage?.("/btw drop"),
    },
    {
      id: "snapshot",
      title: "Git Snapshot Now (/snapshot)",
      description: "Save the working tree as a hidden git snapshot (never your branch)",
      action: () => ctx.sendMessage?.("/snapshot"),
    },
    {
      id: "snapshots",
      title: "List Git Snapshots (/snapshots)",
      description: "Show this chat's git snapshots",
      action: () => ctx.sendMessage?.("/snapshots"),
    },
    {
      id: "rollback",
      title: "Roll Back to Snapshot (/rollback)",
      description: "Restore a git snapshot by number or hash; the current state is saved first",
      argumentHint: "<N or hash>",
      action: () => ctx.open("rollback"),
    },
    {
      id: "stash-list",
      title: "Stashed Drafts (/stash list)",
      description: "List drafts saved with Ctrl+S or /stash",
      keybind: "Ctrl+S stashes",
      action: () => ctx.sendMessage?.("/stash list"),
    },
    {
      id: "stash-pop",
      title: "Restore Latest Draft (/stash pop)",
      description: "Put the newest stashed draft back in the input box",
      action: () => ctx.sendMessage?.("/stash pop"),
    },
    ...(['dark','light','cyberpunk','ocean'] as const).map(name=>({
      id:`theme-${name}`,title:`Theme: ${name[0]!.toUpperCase()+name.slice(1)}`,description:`Select and save the ${name} terminal theme`,
      action:()=>{void Promise.resolve().then(()=>{if(!ctx.setTheme)throw new Error('Theme control is unavailable.');return ctx.setTheme(name);}).catch((error:unknown)=>log.error('Theme selection failed:',error));},
    })),
  ];
}

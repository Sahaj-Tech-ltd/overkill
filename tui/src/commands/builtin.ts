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
    // Context engines: agent slash commands (docs/context-engines.md).
    {
      id: "standing-orders",
      title: "Standing Orders",
      description: "List the standing orders every prompt carries (/orders add|on|off|rm)",
      action: () => ctx.sendMessage?.("/orders"),
    },
    {
      id: "harness-notes",
      title: "Harness Notes",
      description: "Show the harness notes the agent sees next turn (/harness)",
      action: () => ctx.sendMessage?.("/harness"),
    },
    {
      id: "introspection-status",
      title: "Introspection Notes",
      description: "Show this workspace's knowledge notes (/introspect)",
      action: () => ctx.sendMessage?.("/introspect"),
    },
    {
      id: "introspection-regenerate",
      title: "Regenerate Introspection Notes",
      description: "Rebuild CODEBASE, ARCHITECTURE, KNOWN_ISSUES and MODEL_CARD in the background",
      action: () => ctx.sendMessage?.("/introspect regenerate"),
    },
    {
      id: "deep-plan",
      title: "Deep Plan (/deepplan)",
      description: "Map this workspace: write plan.md, an architecture diagram and an HTML plan",
      argumentHint: "[folder]",
      isEnabled: () => !!ctx.sendMessage,
      action: () => ctx.sendMessage?.("/deepplan"),
    },
    {
      id: "variant",
      title: "Compare Models (/variant)…",
      description: "Ask several models the same prompt; answers side by side with cost",
      argumentHint: "<models> -- <prompt>",
      isEnabled: () => !!ctx.promptSlash,
      action: () =>
        ctx.promptSlash?.({
          title: "Compare Models",
          command: "/variant",
          hint: "Models of the current provider, then -- and the prompt. Answers are not added to the chat.",
          placeholder: "gpt-4o-mini gpt-4o -- explain this error",
        }),
    },
    {
      id: "diff",
      title: "Show Diff (/diff)…",
      description: "Unified diff of uncommitted changes against HEAD",
      argumentHint: "[path]",
      isEnabled: () => !!ctx.promptSlash,
      action: () =>
        ctx.promptSlash?.({
          title: "Show Diff",
          command: "/diff",
          hint: "Optional path to narrow the diff; Enter alone shows every change.",
          placeholder: "internal/agent",
          allowEmpty: true,
        }),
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
    ...(['dark','light','cyberpunk','ocean'] as const).map(name=>({
      id:`theme-${name}`,title:`Theme: ${name[0]!.toUpperCase()+name.slice(1)}`,description:`Select and save the ${name} terminal theme`,
      action:()=>{void Promise.resolve().then(()=>{if(!ctx.setTheme)throw new Error('Theme control is unavailable.');return ctx.setTheme(name);}).catch((error:unknown)=>log.error('Theme selection failed:',error));},
    })),
  ];
}

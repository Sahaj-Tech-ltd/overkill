import React, { useState, useCallback, useEffect } from "react";
import { Box, Text, useInput } from "ink";
import { TextInput } from "../text-input.tsx";
import { DialogContainer } from "./dialog-container.tsx";
import { useTheme } from "../../hooks/use-theme.ts";

/** What the palette asks for before sending a slash command. */
export interface SlashPrompt {
  title: string;
  /** Command sent before the typed text, e.g. "/variant". */
  command: string;
  hint: string;
  placeholder: string;
  /** Allow sending the bare command (e.g. /diff with no path). */
  allowEmpty?: boolean;
}

interface SlashInputDialogProps {
  open: boolean;
  prompt: SlashPrompt | null;
  onClose: () => void;
  onSubmit: (message: string) => void;
}

/** Composes the full command from the prompt and the typed text. */
export function slashCommandText(prompt: SlashPrompt, typed: string): string | null {
  const text = typed.trim();
  if (!text && !prompt.allowEmpty) return null;
  return text ? `${prompt.command} ${text}` : prompt.command;
}

function SlashInputHandler({
  value,
  prompt,
  onSubmit,
  onClose,
}: {
  value: string;
  prompt: SlashPrompt;
  onSubmit: (message: string) => void;
  onClose: () => void;
}) {
  useInput((_input, key) => {
    if (key.escape) {
      onClose();
      return;
    }
    if (key.return) {
      const message = slashCommandText(prompt, value);
      if (message) {
        onSubmit(message);
        onClose();
      }
    }
  });
  return null;
}

/** Palette entry point for slash commands that take arguments (/variant, /diff). */
export function SlashInputDialog({
  open,
  prompt,
  onClose,
  onSubmit,
}: SlashInputDialogProps): React.JSX.Element | null {
  const { theme } = useTheme();
  const [value, setValue] = useState("");
  const handleChange = useCallback((val: string) => setValue(val), []);
  useEffect(() => {
    if (open) setValue("");
  }, [open, prompt]);

  if (!open || !prompt) return null;

  return (
    <DialogContainer open={open} onClose={onClose} title={prompt.title}>
      <SlashInputHandler value={value} prompt={prompt} onSubmit={onSubmit} onClose={onClose} />
      <Box marginBottom={1}>
        <Text color={theme.muted}>{prompt.hint}</Text>
      </Box>
      <Box marginBottom={1}>
        <Text color={theme.muted}>{`${prompt.command} `}</Text>
        <TextInput value={value} onChange={handleChange} placeholder={prompt.placeholder} />
      </Box>
      <Box>
        <Text dimColor>Enter to send · Esc to cancel</Text>
      </Box>
    </DialogContainer>
  );
}

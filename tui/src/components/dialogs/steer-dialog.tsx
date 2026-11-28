import React, { useState, useCallback } from "react";
import { Box, Text, useInput } from "ink";
import type { Key } from "ink";
import { TextInput } from "../text-input.tsx";
import { DialogContainer } from "./dialog-container.tsx";
import { useTheme } from "../../hooks/use-theme.ts";

interface SteerDialogProps {
  open: boolean;
  onClose: () => void;
  onSubmit: (message: string) => void;
  /** Reused for other one-line prompts (/btw, /rollback). */
  title?: string;
  prompt?: string;
  placeholder?: string;
}

/** Input handler that only mounts when the dialog is open. */
function SteerInputHandler({
  message,
  setMessage,
  onSubmit,
  onClose,
}: {
  message: string;
  setMessage: (s: string) => void;
  onSubmit: (message: string) => void;
  onClose: () => void;
}) {
  useInput((_input, key) => {
    if (key.escape) {
      onClose();
      return;
    }
    if (key.return) {
      const trimmed = message.trim();
      if (trimmed) {
        onSubmit(trimmed);
        setMessage("");
        onClose();
      }
    }
  });
  return null;
}

export function SteerDialog({
  open,
  onClose,
  onSubmit,
  title = "Steer Agent",
  prompt = "Send a guidance message to the running agent:",
  placeholder = "Type steering message, press Enter to send...",
}: SteerDialogProps): React.JSX.Element | null {
  const { theme } = useTheme();
  const [message, setMessage] = useState("");

  const handleChange = useCallback((val: string) => {
    setMessage(val);
  }, []);

  if (!open) return null;

  return (
    <DialogContainer open={open} onClose={onClose} title={title}>
      <SteerInputHandler
        message={message}
        setMessage={setMessage}
        onSubmit={onSubmit}
        onClose={onClose}
      />
      <Box marginBottom={1}>
        <Text color={theme.muted}>
          {prompt}
        </Text>
      </Box>
      <Box marginBottom={1}>
        <Text color={theme.muted}>{"> "}</Text>
        <TextInput
          value={message}
          onChange={handleChange}
          placeholder={placeholder}
        />
      </Box>
      <Box>
        <Text dimColor>Press Enter to send · Esc to cancel</Text>
      </Box>
    </DialogContainer>
  );
}

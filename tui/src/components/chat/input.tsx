import React, { useEffect } from "react";
import { useInput } from "ink";
import { MultilineInput } from "./multiline-input.tsx";
import { useInputHistory } from "../../hooks/useInputHistory.ts";

interface ChatInputProps {
  onSubmit: (text: string) => void;
  disabled?: boolean;
  /** Draft to load into the box (e.g. /stash pop); applied when nonce changes. */
  injected?: { text: string; nonce: number };
  /** Ctrl+S: stash the current draft. The box clears when it resolves true. */
  onStash?: (text: string) => Promise<boolean>;
}

export function ChatInput({
  onSubmit,
  disabled,
  injected,
  onStash,
}: ChatInputProps): React.JSX.Element {
  const { value, setValue, handleKeyDown, recordSubmit } = useInputHistory();

  useEffect(() => {
    if (injected) setValue(injected.text);
    // Only a new injection (nonce) replaces the draft.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [injected?.nonce]);

  useInput((input, key) => {
    if (disabled || !onStash || !key.ctrl || input !== "s") return;
    const draft = value;
    if (!draft.trim()) return;
    void onStash(draft).then((saved) => {
      if (saved) setValue("");
    });
  });

  return (
    <MultilineInput
      value={value}
      onChange={setValue}
      onKeyDown={handleKeyDown}
      onSubmit={() => {
        const trimmed = value.trim();
        if (trimmed.length > 0) {
          recordSubmit(trimmed);
          onSubmit(trimmed);
        }
      }}
      placeholder={
        disabled
          ? "Thinking..."
          : "Type a message... (Ctrl+Enter to send, Ctrl+S to stash)"
      }
      focus={!disabled}
    />
  );
}

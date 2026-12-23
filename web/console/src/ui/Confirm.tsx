import { useState } from 'react';

interface ConfirmButtonProps {
  label: string;
  /** The question asked before acting, for example "Revoke key laptop?". */
  question: string;
  onConfirm: () => void;
  disabled?: boolean;
}

/** ConfirmButton asks before a change that cannot be undone. */
export function ConfirmButton({ label, question, onConfirm, disabled }: ConfirmButtonProps) {
  const [asking, setAsking] = useState(false);
  if (!asking) {
    return (
      <button
        type="button"
        disabled={disabled}
        onClick={() => {
          setAsking(true);
        }}
        className="text-sm text-red-700 hover:underline disabled:opacity-50"
      >
        {label}
      </button>
    );
  }
  return (
    <span role="group" aria-label={question} className="inline-flex items-center gap-2 text-sm">
      <span>{question}</span>
      <button
        type="button"
        onClick={() => {
          setAsking(false);
          onConfirm();
        }}
        className="rounded bg-red-700 px-2 py-0.5 text-white"
      >
        Confirm
      </button>
      <button
        type="button"
        onClick={() => {
          setAsking(false);
        }}
        className="text-slate-600"
      >
        Cancel
      </button>
    </span>
  );
}

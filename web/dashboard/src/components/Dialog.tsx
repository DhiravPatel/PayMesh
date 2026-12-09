import { useEffect, useId, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { Button } from './Button';
import { describeError, isApiError } from '../api/errors';

export interface DialogProps {
  open: boolean;
  onClose: () => void;
  title: string;
  children: ReactNode;
  footer?: ReactNode;
  /** Optional description id target; the first paragraph is linked by default. */
  size?: 'sm' | 'md' | 'lg';
  /** Prevent closing with Escape (e.g. while a request is in flight). */
  busy?: boolean;
  /** Error of the dialog's request, shown under its content. Toasts are behind an open dialog, where nobody can read them. */
  error?: unknown;
}

/**
 * Modal built on native <dialog>: focus trap, Escape and inert background come from the
 * platform. Focus returns to the previously focused element on close.
 */
export function Dialog({ open, onClose, title, children, footer, size = 'md', busy = false, error }: DialogProps) {
  const ref = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  const restoreFocus = useRef<Element | null>(null);
  // An error from before the dialog was opened again is old news.
  const oldError = useRef<unknown>(null);
  if (!open) oldError.current = error;

  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    if (open && !el.open) {
      restoreFocus.current = document.activeElement;
      if (typeof el.showModal === 'function') el.showModal();
      else el.setAttribute('open', '');
    } else if (!open && el.open) {
      if (typeof el.close === 'function') el.close();
      else el.removeAttribute('open');
      const r = restoreFocus.current;
      if (r instanceof HTMLElement) r.focus();
    }
  }, [open]);

  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const onCancel = (e: Event) => {
      e.preventDefault();
      if (!busy) onClose();
    };
    // Chrome closes a dialog on the second Escape without asking.
    const onClosed = () => {
      if (!open || el.open) return;
      if (busy) el.showModal();
      else onClose();
    };
    el.addEventListener('cancel', onCancel);
    el.addEventListener('close', onClosed);
    return () => {
      el.removeEventListener('cancel', onCancel);
      el.removeEventListener('close', onClosed);
    };
  }, [open, onClose, busy]);

  return (
    <dialog ref={ref} className={`dialog dialog--${size}`} aria-labelledby={titleId} aria-modal="true">
      {open && (
        <div className="dialog__inner">
          <header className="dialog__header">
            <h2 id={titleId}>{title}</h2>
            <button type="button" className="dialog__close" onClick={onClose} disabled={busy} aria-label="Close dialog">
              ×
            </button>
          </header>
          <div className="dialog__body">
            {children}
            {Boolean(error) && error !== oldError.current && (
              <p className="form-error" role="alert">
                {errorText(error)}
              </p>
            )}
          </div>
          {footer && <footer className="dialog__footer">{footer}</footer>}
        </div>
      )}
    </dialog>
  );
}

const errorText = (e: unknown) => describeError(e) + (isApiError(e) && e.requestId ? ` (request ${e.requestId})` : '');

export interface ConfirmDialogProps {
  open: boolean;
  title: string;
  /** The exact effect of the action (spec 14.4). */
  effect: ReactNode;
  confirmLabel: string;
  tone?: 'danger' | 'primary';
  onConfirm: () => Promise<unknown> | void;
  onClose: () => void;
  /** Extra form content (e.g. a reason select). */
  children?: ReactNode;
  confirmDisabled?: boolean;
}

/** Confirmation stating the exact effect of a destructive or financial action. */
export function ConfirmDialog({
  open,
  title,
  effect,
  confirmLabel,
  tone = 'danger',
  onConfirm,
  onClose,
  children,
  confirmDisabled,
}: ConfirmDialogProps) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (open) setError(null);
  }, [open]);

  const run = async () => {
    setBusy(true);
    setError(null);
    try {
      await onConfirm();
      onClose();
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={title}
      busy={busy}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant={tone} onClick={run} loading={busy} disabled={confirmDisabled}>
            {confirmLabel}
          </Button>
        </>
      }
    >
      <div className="confirm__effect">{effect}</div>
      {children}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </Dialog>
  );
}

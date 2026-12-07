import { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { api } from '../api/client';
import type { ApiClient } from '../api/client';
import type { ReauthRequest, ReauthResponse } from '../api/types';
import { describeError } from '../api/errors';
import { Button } from './Button';
import { Dialog } from './Dialog';
import { TextField } from './Field';
import { PasswordField } from './PasswordField';

const ReauthContext = createContext<(() => Promise<boolean>) | null>(null);

/**
 * Proactively asks for re-authentication (e.g. before activating a live routing policy).
 * Resolves true when the user re-authenticated.
 */
export function useReauth(): () => Promise<boolean> {
  const ctx = useContext(ReauthContext);
  if (!ctx) throw new Error('useReauth must be used inside <ReauthProvider>');
  return ctx;
}

/**
 * Registers the client's re-auth handler. When an API call returns
 * `403 reauthentication_required`, this asks for the password (and TOTP when the user has MFA)
 * and lets the client retry the original request with the same Idempotency-Key.
 */
export function ReauthProvider({
  children,
  client = api,
  mfaEnabled = false,
}: {
  children: ReactNode;
  client?: ApiClient;
  mfaEnabled?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const pending = useRef<{ promise: Promise<boolean>; resolve: (ok: boolean) => void } | null>(null);

  const request = useCallback(() => {
    if (!pending.current) {
      let resolve!: (ok: boolean) => void;
      const promise = new Promise<boolean>((r) => {
        resolve = r;
      });
      pending.current = { promise, resolve };
      setOpen(true);
    }
    return pending.current.promise;
  }, []);

  useEffect(() => {
    client.reauthHandler = request;
    return () => {
      client.reauthHandler = null;
    };
  }, [client, request]);

  const finish = useCallback((ok: boolean) => {
    pending.current?.resolve(ok);
    pending.current = null;
    setOpen(false);
  }, []);

  return (
    <ReauthContext.Provider value={request}>
      {children}
      <ReauthDialog client={client} open={open} mfaEnabled={mfaEnabled} onDone={finish} />
    </ReauthContext.Provider>
  );
}

function ReauthDialog({
  client,
  open,
  mfaEnabled,
  onDone,
}: {
  client: ApiClient;
  open: boolean;
  mfaEnabled: boolean;
  onDone: (ok: boolean) => void;
}) {
  const [password, setPassword] = useState('');
  const [totp, setTotp] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (!open) {
      setPassword('');
      setTotp('');
      setError(null);
    }
  }, [open]);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await reauthWith(client, { password, ...(totp ? { totp_code: totp } : {}) });
      onDone(true);
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog open={open} onClose={() => onDone(false)} title="Confirm it's you" size="sm" busy={busy}>
      <form onSubmit={submit} className="form">
        <p>This is a sensitive action. Enter your password to continue; the action will then be retried automatically.</p>
        <PasswordField
          label="Password"
          autoComplete="current-password"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          required
          autoFocus
        />
        <TextField
          label={mfaEnabled ? 'Authenticator code' : 'Authenticator code (if enabled)'}
          inputMode="numeric"
          autoComplete="one-time-code"
          pattern="[0-9]{6}"
          maxLength={6}
          value={totp}
          onChange={(e) => setTotp(e.target.value.replace(/\D/g, ''))}
          required={mfaEnabled}
        />
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        <div className="form-actions">
          <Button onClick={() => onDone(false)} disabled={busy}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={busy}>
            Confirm and continue
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

function reauthWith(client: ApiClient, body: ReauthRequest): Promise<ReauthResponse> {
  return client.post<ReauthResponse>('/v1/auth/reauth', body, { skipAuthRedirect: true, skipReauth: true });
}

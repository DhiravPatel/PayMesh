import { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { api } from '../api/client';
import type { ApiClient } from '../api/client';
import type { ReauthRequest, ReauthResponse, SecondFactor } from '../api/types';
import { describeError, isApiError, mfaChallengeOf } from '../api/errors';
import type { MfaChallenge } from '../api/errors';
import { Button } from './Button';
import { Dialog } from './Dialog';
import { PasswordField } from './PasswordField';
import { SecondFactorForm } from './SecondFactor';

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
 * `403 reauthentication_required`, this asks for the password (then, when the account has one,
 * the second factor) and lets the client retry the original request with the same Idempotency-Key.
 */
export function ReauthProvider({ children, client = api }: { children: ReactNode; client?: ApiClient }) {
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
      <Dialog open={open} onClose={() => finish(false)} title="Confirm it's you" size="sm">
        <ReauthForm
          client={client}
          intro="This is a sensitive action. Enter your password to continue; the action will then be retried automatically."
          onDone={() => finish(true)}
          onCancel={() => finish(false)}
        />
      </Dialog>
    </ReauthContext.Provider>
  );
}

/**
 * Re-authentication (POST /v1/auth/reauth): the password, then the second factor when the
 * server asks for one (401 mfa_required). A re-authentication with a second factor also marks the
 * session as verified with it, which is how the two-step verification gate is passed by someone
 * who already has a factor.
 */
export function ReauthForm({
  client = api,
  intro,
  submitLabel = 'Confirm and continue',
  onDone,
  onCancel,
  cancelLabel = 'Cancel',
}: {
  client?: ApiClient;
  intro?: ReactNode;
  submitLabel?: string;
  onDone: () => void;
  onCancel?: () => void;
  cancelLabel?: string;
}) {
  const [password, setPassword] = useState('');
  const [challenge, setChallenge] = useState<MfaChallenge | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const send = (factor: SecondFactor = {}) => reauthWith(client, { password, ...factor });

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await send();
      setPassword('');
      onDone();
    } catch (err) {
      const c = mfaChallengeOf(err);
      if (c) setChallenge(c);
      else if (isApiError(err) && err.code === 'authentication_failed' && err.param === 'password') setError('Incorrect password.');
      else setError(describeError(err));
    } finally {
      setBusy(false);
    }
  };

  const cancel = onCancel && (
    <Button className="btn--block" variant="ghost" onClick={onCancel} disabled={busy}>
      {cancelLabel}
    </Button>
  );

  if (challenge) {
    return (
      <SecondFactorForm
        challenge={challenge}
        submitLabel={submitLabel}
        onSubmit={async (factor) => {
          await send(factor);
          setPassword('');
          onDone();
        }}
        onRefreshChallenge={async () => {
          try {
            await send();
          } catch (err) {
            const c = mfaChallengeOf(err);
            if (c) return c;
            throw err;
          }
          onDone();
          return null;
        }}
        footer={cancel}
      />
    );
  }

  return (
    <form onSubmit={submit} className="form">
      {intro && <p>{intro}</p>}
      <PasswordField
        label="Password"
        autoComplete="current-password"
        value={password}
        onChange={(e) => setPassword(e.target.value)}
        required
        autoFocus
      />
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="form-actions">
        {onCancel && (
          <Button onClick={onCancel} disabled={busy}>
            {cancelLabel}
          </Button>
        )}
        <Button type="submit" variant="primary" loading={busy}>
          {submitLabel}
        </Button>
      </div>
    </form>
  );
}

async function reauthWith(client: ApiClient, body: ReauthRequest): Promise<ReauthResponse> {
  const send = () => client.post<ReauthResponse>('/v1/auth/reauth', body, { skipAuthRedirect: true, skipReauth: true });
  try {
    return await send();
  } catch (e) {
    // The session itself has ended, which is not a wrong password.
    if (isApiError(e) && e.code === 'authentication_required' && (await client.onUnauthorized?.())) return send();
    throw e;
  }
}

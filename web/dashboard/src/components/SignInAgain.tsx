import { useState } from 'react';
import type { FormEvent } from 'react';
import { auth } from '../api/endpoints';
import { describeError, isApiError, mfaChallengeOf } from '../api/errors';
import type { MfaChallenge } from '../api/errors';
import type { SecondFactor } from '../api/types';
import { useSession } from '../lib/session';
import { Button } from './Button';
import { Dialog } from './Dialog';
import { PasswordField } from './PasswordField';
import { SecondFactorForm } from './SecondFactor';

/** Shown over the page when the session has ended, so nothing typed there is lost. */
export function SignInAgain() {
  const { expired } = useSession();
  return (
    // busy: Escape must not throw away the page behind it.
    <Dialog open={expired} onClose={() => undefined} title="Sign in again" size="sm" busy>
      <div className="sign-in-again">
        <SignInForm />
      </div>
    </Dialog>
  );
}

function SignInForm() {
  const { user, signedInAgain } = useSession();
  const [password, setPassword] = useState('');
  const [challenge, setChallenge] = useState<MfaChallenge | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const send = async (factor: SecondFactor = {}) => signedInAgain(await auth.login({ email: user?.email ?? '', password, ...factor }));
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await send();
    } catch (err) {
      const c = mfaChallengeOf(err);
      if (c) setChallenge(c);
      else setError(isApiError(err) && err.code === 'authentication_failed' ? 'Incorrect password.' : describeError(err));
    } finally {
      setBusy(false);
    }
  };
  const other = (
    <Button variant="ghost" className="btn--block" onClick={() => signedInAgain(null)} disabled={busy}>
      Use another account
    </Button>
  );
  if (challenge) {
    return (
      <SecondFactorForm
        challenge={challenge}
        submitLabel="Verify and sign in"
        onSubmit={send}
        onRefreshChallenge={async () => {
          try {
            await send();
            return null;
          } catch (err) {
            const c = mfaChallengeOf(err);
            if (c) return c;
            throw err;
          }
        }}
        footer={other}
      />
    );
  }
  return (
    <form onSubmit={submit} className="form">
      <p>
        Your session has ended. Sign in as <strong>{user?.email}</strong> to continue where you were.
      </p>
      <PasswordField label="Password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} required autoFocus />
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <Button type="submit" variant="primary" className="btn--block" loading={busy}>
        Sign in
      </Button>
      {other}
    </form>
  );
}

import { useState } from 'react';
import type { FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { auth } from '../api/endpoints';
import { describeError, isApiError, mfaChallengeOf } from '../api/errors';
import type { MfaChallenge } from '../api/errors';
import type { SecondFactor } from '../api/types';
import { Button } from '../components/Button';
import { PasswordField } from '../components/PasswordField';
import { SecondFactorForm } from '../components/SecondFactor';
import { AuthLayout } from '../layout/AuthLayout';
import { takeFragmentToken } from '../lib/fragmentToken';
import { useSession } from '../lib/session';

/** What the invitee does: choose a password for a new account, or confirm with an existing one. */
type Mode = 'new' | 'existing';

const RETRY_HINT: Record<Mode, string> = {
  new: 'If you already have a PayMesh account with this email address, choose "I already have a PayMesh account" and enter its current password.',
  existing: 'Check your current password. If it is right, the link has expired or was already used: ask an account owner for a new invitation.',
};

/**
 * Completes an invitation (POST /v1/auth/invitations/accept). A new invitee chooses a password;
 * someone who already has a PayMesh account confirms with its current password, which does not
 * change; when that account has two-step verification the server asks for the second factor too
 * (401 mfa_required). The server decides which applies and answers both the same way, so the page asks.
 * The invitation link is /dashboard/accept-invite#token=...
 */
export default function AcceptInvite() {
  const { status, refresh } = useSession();
  const [token] = useState(takeFragmentToken);
  const [mode, setMode] = useState<Mode>('new');
  const [password, setPassword] = useState('');
  const [confirm, setConfirm] = useState('');
  const [challenge, setChallenge] = useState<MfaChallenge | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [hint, setHint] = useState<string | null>(null);
  const [mismatch, setMismatch] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);

  const switchMode = (next: Mode) => {
    setMode(next);
    setPassword('');
    setConfirm('');
    setChallenge(null);
    setError(null);
    setHint(null);
    setMismatch(null);
  };

  const send = (factor: SecondFactor = {}) => auth.acceptInvitation({ token, password, ...factor });

  const accepted = () => {
    if (status === 'authenticated') void refresh(); // the account switcher gets the new account
    setPassword('');
    setConfirm('');
    setChallenge(null);
    setDone(true);
  };

  const refused = (err: unknown) => {
    setError(isApiError(err) && err.code === 'invalid_request' ? err.message : describeError(err));
    if (isApiError(err) && err.code === 'invalid_request' && err.param === 'token') setHint(RETRY_HINT[mode]);
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError(null);
    setHint(null);
    if (mode === 'new' && password !== confirm) {
      setMismatch('The passwords do not match.');
      return;
    }
    setMismatch(null);
    setBusy(true);
    try {
      await send();
      accepted();
    } catch (err) {
      const c = mfaChallengeOf(err);
      if (c) setChallenge(c);
      else refused(err);
    } finally {
      setBusy(false);
    }
  };

  if (challenge && !done) {
    return (
      <AuthLayout title="Confirm it's you" lead="Your PayMesh account has two-step verification. Confirm with it to accept the invitation.">
        <SecondFactorForm
          challenge={challenge}
          submitLabel="Accept invitation"
          onSubmit={async (factor) => {
            try {
              await send(factor);
            } catch (err) {
              // The invitation itself was refused: back to the password step, which explains it.
              if (isApiError(err) && err.code === 'invalid_request' && err.param === 'token') {
                setChallenge(null);
                refused(err);
                return;
              }
              throw err;
            }
            accepted();
          }}
          onRefreshChallenge={async () => {
            try {
              await send();
            } catch (err) {
              const c = mfaChallengeOf(err);
              if (c) return c;
              throw err;
            }
            accepted();
            return null;
          }}
          footer={
            <Button variant="ghost" className="btn--block" onClick={() => setChallenge(null)}>
              Back
            </Button>
          }
        />
      </AuthLayout>
    );
  }

  return (
    <AuthLayout
      title="Accept your invitation"
      lead="Choose a password to finish setting up your PayMesh account. If you already have one, confirm with your current password instead."
    >
      {done ? (
        <>
          <p role="status">
            {mode === 'new'
              ? 'Your password is set. Sign in with your email address and the new password.'
              : 'You have joined the account. Sign in with your email address and your password, then pick the account from the account switcher.'}
          </p>
          <Link to="/login" className="btn btn--primary btn--block">
            Go to sign in
          </Link>
        </>
      ) : !token ? (
        <p className="form-error" role="alert">
          This invitation link is incomplete. Open the full link you received, or ask an account owner for a new invitation.
        </p>
      ) : (
        <form onSubmit={submit} className="form">
          {mode === 'new' ? (
            <>
              <PasswordField
                label="New password"
                autoComplete="new-password"
                meter
                minLength={12}
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                required
                autoFocus
              />
              <PasswordField
                label="Confirm password"
                autoComplete="new-password"
                value={confirm}
                onChange={(e) => setConfirm(e.target.value)}
                error={mismatch}
                required
              />
            </>
          ) : (
            <>
              <PasswordField
                label="Current password"
                autoComplete="current-password"
                hint="The password you sign in to PayMesh with. It does not change."
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                required
                autoFocus
              />
            </>
          )}
          {error && (
            <p className="form-error" role="alert">
              {error}
              {hint && (
                <>
                  <br />
                  {hint}
                </>
              )}
            </p>
          )}
          <Button type="submit" variant="primary" loading={busy} className="btn--block">
            {mode === 'new' ? 'Set password' : 'Accept invitation'}
          </Button>
          <Button variant="ghost" className="btn--block" onClick={() => switchMode(mode === 'new' ? 'existing' : 'new')}>
            {mode === 'new' ? 'I already have a PayMesh account' : 'I am new to PayMesh'}
          </Button>
        </form>
      )}
    </AuthLayout>
  );
}

import { useState } from 'react';
import type { FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { auth } from '../api/endpoints';
import { describeError, isApiError } from '../api/errors';
import { Button } from '../components/Button';
import { TextField } from '../components/Field';
import { PasswordField } from '../components/PasswordField';
import { AuthLayout } from '../layout/AuthLayout';

/** Reads the one-time token from "#token=..." and removes it from the address bar. */
function takeToken(): string {
  const hash = window.location.hash.replace(/^#/, '');
  const token = new URLSearchParams(hash).get('token') ?? '';
  if (hash) window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search);
  return token;
}

/** What the invitee does: choose a password for a new account, or confirm with an existing one. */
type Mode = 'new' | 'existing';

const RETRY_HINT: Record<Mode, string> = {
  new: 'If you already have a PayMesh account with this email address, choose "I already have a PayMesh account" and enter its current password.',
  existing: 'Check your current password. If it is right, the link has expired or was already used: ask an account owner for a new invitation.',
};

/**
 * Completes an invitation (POST /v1/auth/invitations/accept). A new invitee chooses a password;
 * someone who already has a PayMesh account confirms with its current password, which does not
 * change; when that account has two-factor authentication the server asks for a code too
 * (mfa_required). The server decides which applies and answers both the same way, so the page asks.
 * The invitation link is /dashboard/accept-invite#token=...
 */
export default function AcceptInvite() {
  const [token] = useState(takeToken);
  const [mode, setMode] = useState<Mode>('new');
  const [password, setPassword] = useState('');
  const [confirm, setConfirm] = useState('');
  const [totp, setTotp] = useState('');
  const [mfaRequired, setMfaRequired] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [hint, setHint] = useState<string | null>(null);
  const [mismatch, setMismatch] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);

  const switchMode = (next: Mode) => {
    setMode(next);
    setPassword('');
    setConfirm('');
    setTotp('');
    setMfaRequired(false);
    setError(null);
    setHint(null);
    setMismatch(null);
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
      await auth.acceptInvitation({ token, password, ...(mfaRequired && totp ? { totp_code: totp } : {}) });
      setPassword('');
      setConfirm('');
      setTotp('');
      setDone(true);
    } catch (err) {
      if (isApiError(err) && err.code === 'mfa_required') {
        setMfaRequired(true);
        setError(mfaRequired ? 'Enter the 6-digit code from your authenticator app.' : null);
        return;
      }
      setError(isApiError(err) && err.code === 'invalid_request' ? err.message : describeError(err));
      if (isApiError(err) && err.code === 'invalid_request' && err.param === 'token') setHint(RETRY_HINT[mode]);
    } finally {
      setBusy(false);
    }
  };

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
              {mfaRequired && (
                <TextField
                  label="Authenticator code"
                  hint="Two-factor authentication is enabled for this account."
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  pattern="[0-9]{6}"
                  maxLength={6}
                  value={totp}
                  onChange={(e) => setTotp(e.target.value.replace(/\D/g, ''))}
                  required
                  autoFocus
                />
              )}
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

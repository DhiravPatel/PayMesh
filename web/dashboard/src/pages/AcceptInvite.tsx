import { useState } from 'react';
import type { FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { auth } from '../api/endpoints';
import { describeError, isApiError } from '../api/errors';
import { Button } from '../components/Button';
import { TextField } from '../components/Field';

/** Reads the one-time token from "#token=..." and removes it from the address bar. */
function takeToken(): string {
  const hash = window.location.hash.replace(/^#/, '');
  const token = new URLSearchParams(hash).get('token') ?? '';
  if (hash) window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search);
  return token;
}

/**
 * Completes an invitation (POST /v1/auth/invitations/accept): the invitee chooses a password,
 * then signs in normally. The invitation link is /dashboard/accept-invite#token=...
 */
export default function AcceptInvite() {
  const [token] = useState(takeToken);
  const [password, setPassword] = useState('');
  const [confirm, setConfirm] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [mismatch, setMismatch] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError(null);
    if (password !== confirm) {
      setMismatch('The passwords do not match.');
      return;
    }
    setMismatch(null);
    setBusy(true);
    try {
      await auth.acceptInvitation({ token, password });
      setPassword('');
      setConfirm('');
      setDone(true);
    } catch (err) {
      setError(isApiError(err) && err.code === 'invalid_request' ? err.message : describeError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <main className="login" id="main">
      <div className="login__card">
        <p className="brand brand--dark">PayMesh</p>
        <h1>Accept your invitation</h1>
        {done ? (
          <>
            <p role="status">Your password is set. Sign in with your email address and the new password.</p>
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
            <TextField
              label="New password"
              type="password"
              autoComplete="new-password"
              hint="At least 12 characters."
              minLength={12}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              required
              autoFocus
            />
            <TextField
              label="Confirm password"
              type="password"
              autoComplete="new-password"
              value={confirm}
              onChange={(e) => setConfirm(e.target.value)}
              error={mismatch}
              required
            />
            {error && (
              <p className="form-error" role="alert">
                {error}
              </p>
            )}
            <Button type="submit" variant="primary" loading={busy} className="btn--block">
              Set password
            </Button>
          </form>
        )}
      </div>
    </main>
  );
}

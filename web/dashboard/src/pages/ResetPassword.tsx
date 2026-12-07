import { useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { auth } from '../api/endpoints';
import { describeError, isApiError, mfaChallengeOf } from '../api/errors';
import type { MfaChallenge } from '../api/errors';
import type { SecondFactor } from '../api/types';
import { Button } from '../components/Button';
import { PasswordField } from '../components/PasswordField';
import { SecondFactorForm } from '../components/SecondFactor';
import { AuthLayout } from '../layout/AuthLayout';
import { takeFragmentToken } from '../lib/fragmentToken';
import { MAX_PASSWORD_LENGTH, MIN_PASSWORD_LENGTH } from '../lib/passwordStrength';
import { useSession } from '../lib/session';

const TOKEN_PROBLEM = 'This reset link is not valid any more: it has expired or was already used.';

/**
 * Sets a new password from an e-mailed link, /dashboard/reset-password#token=… (POST
 * /v1/auth/password/reset). A reset never replaces the second factor: an account that has one
 * confirms with it (401 mfa_required). Success ends every session of the account, so the page
 * goes to sign-in.
 */
export default function ResetPassword() {
  const navigate = useNavigate();
  const { status, logout } = useSession();
  const [token] = useState(takeFragmentToken);
  const [password, setPassword] = useState('');
  const [confirm, setConfirm] = useState('');
  const [challenge, setChallenge] = useState<MfaChallenge | null>(null);
  const [passwordError, setPasswordError] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [tokenInvalid, setTokenInvalid] = useState(false);
  const [busy, setBusy] = useState(false);

  const send = (factor: SecondFactor = {}) => auth.resetPassword({ token, password, ...factor });

  const finish = async () => {
    setPassword('');
    setConfirm('');
    // The reset ended every session of the account, including one signed in here.
    if (status === 'authenticated') await logout();
    navigate('/login', { replace: true, state: { notice: 'Your password has been reset. Sign in with your new password.' } });
  };

  /** Handles refusals of the token or password; returns false for anything else. */
  const refused = (err: unknown): boolean => {
    if (!isApiError(err) || err.code !== 'invalid_request') return false;
    if (err.param === 'token') {
      setTokenInvalid(true);
      return true;
    }
    if (err.param === 'password') {
      setChallenge(null);
      setPasswordError(err.message);
      return true;
    }
    return false;
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError(null);
    const n = [...password].length;
    if (n < MIN_PASSWORD_LENGTH || n > MAX_PASSWORD_LENGTH) {
      setPasswordError(`Use ${MIN_PASSWORD_LENGTH} to ${MAX_PASSWORD_LENGTH} characters.`);
      return;
    }
    if (password !== confirm) {
      setPasswordError('The passwords do not match.');
      return;
    }
    setPasswordError(null);
    setBusy(true);
    try {
      await send();
      await finish();
    } catch (err) {
      const c = mfaChallengeOf(err);
      if (c) setChallenge(c);
      else if (!refused(err)) setError(isApiError(err) && err.status === 429 ? 'Too many attempts. Wait a few minutes, then try again.' : describeError(err));
    } finally {
      setBusy(false);
    }
  };

  if (!token || tokenInvalid) {
    return (
      <AuthLayout title="Reset your password" footer={<Link to="/login">Back to sign in</Link>}>
        <p className="form-error" role="alert">
          {tokenInvalid ? TOKEN_PROBLEM : 'This reset link is incomplete. Open the full link from the e-mail.'}
        </p>
        <Link to="/forgot-password" className="btn btn--primary btn--block">
          Ask for a new link
        </Link>
      </AuthLayout>
    );
  }

  if (challenge) {
    return (
      <AuthLayout title="Confirm it's you" lead="Your account has two-step verification. Confirm with it to set the new password.">
        <SecondFactorForm
          challenge={challenge}
          submitLabel="Set new password"
          onSubmit={async (factor) => {
            try {
              await send(factor);
            } catch (err) {
              if (refused(err)) return;
              throw err;
            }
            await finish();
          }}
          onRefreshChallenge={async () => {
            try {
              await send();
            } catch (err) {
              const c = mfaChallengeOf(err);
              if (c) return c;
              if (refused(err)) return null;
              throw err;
            }
            await finish();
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
      title="Choose a new password"
      lead="Every device signed in to your account will be signed out."
      footer={<Link to="/login">Back to sign in</Link>}
    >
      <form className="form" onSubmit={submit} noValidate>
        <PasswordField
          label="New password"
          autoComplete="new-password"
          meter
          minLength={MIN_PASSWORD_LENGTH}
          hint={`At least ${MIN_PASSWORD_LENGTH} characters. Avoid common passwords and your e-mail address.`}
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          error={passwordError}
          required
          autoFocus
        />
        <PasswordField label="Confirm new password" autoComplete="new-password" value={confirm} onChange={(e) => setConfirm(e.target.value)} required />
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        <Button type="submit" variant="primary" loading={busy} className="btn--block" disabled={!password || !confirm}>
          Set new password
        </Button>
      </form>
    </AuthLayout>
  );
}

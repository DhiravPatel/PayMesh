import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { Link, Navigate, useLocation } from 'react-router-dom';
import { auth } from '../api/endpoints';
import { describeError, isApiError, mfaChallengeOf } from '../api/errors';
import type { MfaChallenge } from '../api/errors';
import { useSession } from '../lib/session';
import { getAssertion, webauthnSupported, WebAuthnError } from '../lib/webauthn';
import { Button } from '../components/Button';
import { TextField } from '../components/Field';
import { PasswordField } from '../components/PasswordField';
import { SecondFactorForm } from '../components/SecondFactor';
import { AuthLayout } from '../layout/AuthLayout';

interface LoginState {
  from?: string;
  /** Confirmation shown above the form, e.g. after a password reset. */
  notice?: string;
}

/**
 * Sign-in: email and password, then (when the server answers 401 mfa_required) the second
 * factor. The password stays in memory for the second request and is cleared once signed in.
 *
 * Or a passkey (browsers with WebAuthn): POST /v1/auth/passkey/options, navigator.credentials.get
 * (the browser offers the passkeys it holds for this site) and POST /v1/auth/passkey/login, which
 * answers like the password sign-in, so the same session handling and gates follow.
 */
export default function Login() {
  const { status, establish } = useSession();
  const location = useLocation();
  const state = (location.state as LoginState | null) ?? {};
  const from = state.from ?? '/';
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [challenge, setChallenge] = useState<MfaChallenge | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [passkeyError, setPasskeyError] = useState<string | null>(null);
  const [passkeyBusy, setPasskeyBusy] = useState(false);
  const prompt = useRef<AbortController | null>(null);
  useEffect(() => () => prompt.current?.abort(), []); // close a passkey prompt left open

  if (status === 'authenticated') return <Navigate to={from.startsWith('/login') ? '/' : from} replace />;

  const signInWithPasskey = async () => {
    setPasskeyBusy(true);
    setPasskeyError(null);
    setError(null);
    try {
      // The challenge is single use: every attempt starts with fresh options.
      const { publicKey } = await auth.passkeyOptions();
      prompt.current?.abort();
      prompt.current = new AbortController();
      const credential = await getAssertion(publicKey, prompt.current.signal);
      const s = await auth.passkeyLogin({ credential });
      setPassword('');
      establish(s);
    } catch (err) {
      // Cancelling the browser prompt (or no passkey for this site) is not an error: stay on the page.
      if (err instanceof WebAuthnError) {
        if (err.kind !== 'cancelled') setPasskeyError(err.message);
      } else if (isApiError(err) && err.code === 'authentication_failed') setPasskeyError('This passkey could not sign you in.');
      else if (isApiError(err) && err.status === 503) setPasskeyError('Passkeys are not available on this server. Sign in with your email and password.');
      else setPasskeyError(describeError(err));
    } finally {
      setPasskeyBusy(false);
    }
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    setPasskeyError(null);
    try {
      const s = await auth.login({ email, password });
      setPassword('');
      establish(s);
    } catch (err) {
      const c = mfaChallengeOf(err);
      if (c) setChallenge(c);
      else if (isApiError(err) && err.code === 'authentication_failed') setError('Incorrect email or password.');
      else setError(describeError(err));
    } finally {
      setBusy(false);
    }
  };

  if (challenge) {
    return (
      <AuthLayout title="Confirm it's you" lead={<>Two-step verification is on for <strong>{email}</strong>.</>}>
        <SecondFactorForm
          challenge={challenge}
          submitLabel="Verify and sign in"
          onSubmit={async (factor) => {
            const s = await auth.login({ email, password, ...factor });
            setPassword('');
            establish(s);
          }}
          onRefreshChallenge={async () => {
            try {
              const s = await auth.login({ email, password });
              setPassword('');
              establish(s);
              return null;
            } catch (err) {
              const c = mfaChallengeOf(err);
              if (c) return c;
              throw err;
            }
          }}
          footer={
            <Button
              variant="ghost"
              className="btn--block"
              onClick={() => {
                setChallenge(null);
                setPassword('');
                setError(null);
              }}
            >
              Back to sign in
            </Button>
          }
        />
      </AuthLayout>
    );
  }

  return (
    <AuthLayout
      title="Sign in to your dashboard"
      lead="Use the email address and password of your PayMesh account."
      footer={
        <>
          New to PayMesh? <a href="/">See what it does</a>
        </>
      }
    >
      {state.notice && (
        <p className="callout" role="status">
          {state.notice}
        </p>
      )}
      <form onSubmit={submit} className="form" noValidate={false}>
        <TextField
          label="Email"
          type="email"
          autoComplete="username"
          value={email}
          onChange={(e) => setEmail(e.target.value)}
          required
          autoFocus
        />
        <PasswordField
          label="Password"
          autoComplete="current-password"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          required
        />
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        <Button type="submit" variant="primary" loading={busy} disabled={passkeyBusy} className="btn--block">
          Sign in
        </Button>
        {/* After the button, so Tab from the password still goes straight to Sign in. */}
        <p className="login__links">
          <Link to="/forgot-password">Forgot your password?</Link>
        </p>
      </form>
      {webauthnSupported() && (
        <div className="login__passkey">
          <p className="login__or" aria-hidden="true">
            <span>or</span>
          </p>
          <Button variant="secondary" loading={passkeyBusy} disabled={busy} className="btn--block" onClick={() => void signInWithPasskey()}>
            Sign in with a passkey
          </Button>
          {passkeyError && (
            <p className="form-error" role="alert">
              {passkeyError}
            </p>
          )}
        </div>
      )}
    </AuthLayout>
  );
}

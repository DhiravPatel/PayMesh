import { useState } from 'react';
import type { FormEvent } from 'react';
import { Navigate, useLocation } from 'react-router-dom';
import { auth } from '../api/endpoints';
import { describeError, isApiError } from '../api/errors';
import { useSession } from '../lib/session';
import { Button } from '../components/Button';
import { TextField } from '../components/Field';
import { PasswordField } from '../components/PasswordField';
import { AuthLayout } from '../layout/AuthLayout';

export default function Login() {
  const { status, establish } = useSession();
  const location = useLocation();
  const from = (location.state as { from?: string } | null)?.from ?? '/';
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [totp, setTotp] = useState('');
  const [mfaRequired, setMfaRequired] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  if (status === 'authenticated') return <Navigate to={from.startsWith('/login') ? '/' : from} replace />;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const s = await auth.login({ email, password, ...(mfaRequired && totp ? { totp_code: totp } : {}) });
      setPassword('');
      establish(s);
    } catch (err) {
      if (isApiError(err) && err.code === 'mfa_required') {
        setMfaRequired(true);
        setError(mfaRequired ? 'Enter the 6-digit code from your authenticator app.' : null);
      } else if (isApiError(err) && err.code === 'authentication_failed') {
        setError(mfaRequired ? 'Incorrect email, password or authenticator code.' : 'Incorrect email or password.');
      } else {
        setError(describeError(err));
      }
    } finally {
      setBusy(false);
    }
  };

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
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        <Button type="submit" variant="primary" loading={busy} className="btn--block">
          {mfaRequired ? 'Verify and sign in' : 'Sign in'}
        </Button>
      </form>
    </AuthLayout>
  );
}

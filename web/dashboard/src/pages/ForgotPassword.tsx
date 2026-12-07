import { useState } from 'react';
import type { FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { auth } from '../api/endpoints';
import { describeError, isApiError } from '../api/errors';
import { Button } from '../components/Button';
import { TextField } from '../components/Field';
import { AuthLayout } from '../layout/AuthLayout';

/**
 * Asks for a password reset link (POST /v1/auth/password/forgot). The answer is the same whether
 * or not the address has an account, so the page says so too.
 */
export default function ForgotPassword() {
  const [email, setEmail] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [sent, setSent] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await auth.forgotPassword(email.trim());
      setSent(true);
    } catch (err) {
      if (isApiError(err) && err.status === 503) {
        setError('Password reset by e-mail is not set up on this server. Ask an administrator of your account.');
      } else if (isApiError(err) && err.status === 429) {
        setError('Too many reset requests. Wait a few minutes, then try again.');
      } else {
        setError(describeError(err));
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <AuthLayout
      title="Reset your password"
      lead="Enter the email address of your PayMesh account. We will e-mail you a link to choose a new password."
      footer={<Link to="/login">Back to sign in</Link>}
    >
      {sent ? (
        <p role="status" className="callout">
          If an account exists for that address, we have sent a link. It expires in 30 minutes.
        </p>
      ) : (
        <form className="form" onSubmit={submit}>
          <TextField
            label="Email"
            type="email"
            autoComplete="username"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            required
            autoFocus
          />
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
          <Button type="submit" variant="primary" loading={busy} className="btn--block">
            Send reset link
          </Button>
        </form>
      )}
    </AuthLayout>
  );
}

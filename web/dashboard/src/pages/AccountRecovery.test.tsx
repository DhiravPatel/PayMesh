import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
// Load the lazy pages up front, so the first query does not also wait for their import.
import './ForgotPassword';
import './Login';
import './ResetPassword';
import './payments/PaymentsList';
import { ASSERTION_JSON, EMPTY_LIST, SESSION, mfaRequired, mockFetch, mockWebAuthn, renderApp, requestOptions, unmockWebAuthn } from '../test/utils';
import type { MockRequest } from '../test/utils';

const NO_SESSION = { status: 401, body: { error: { type: 'authentication_error', code: 'authentication_failed', message: 'no session' } } };
const PASSWORD = 'correct horse battery staple';
const invalid = (param: string, message: string) => ({ status: 400, body: { error: { type: 'invalid_request_error', code: 'invalid_request', param, message } } });
const bodies = (calls: MockRequest[], path: string) => calls.filter((c) => c.url.pathname === path).map((c) => c.body);

afterEach(() => unmockWebAuthn());

describe('Sign-in with a second factor', () => {
  async function passwordStep(user: ReturnType<typeof userEvent.setup>) {
    await user.type(await screen.findByLabelText(/^Email/), 'ops@merchant.example');
    await user.type(screen.getByLabelText(/^Password/), PASSWORD);
    await user.click(screen.getByRole('button', { name: 'Sign in' }));
  }

  it('signs in with a security key', async () => {
    const user = userEvent.setup();
    mockWebAuthn();
    const { calls } = mockFetch({
      'GET /v1/auth/session': NO_SESSION,
      'POST /v1/auth/login': (r) => ((r.body as { webauthn?: unknown }).webauthn ? { body: SESSION } : mfaRequired(['webauthn', 'recovery_code'], requestOptions('c1'))),
      'GET /v1/payments': { body: EMPTY_LIST },
      'GET /v1/admin/connections': { body: EMPTY_LIST },
    });
    renderApp('/payments');
    await passwordStep(user);
    await user.click(await screen.findByRole('button', { name: 'Use your security key' }));
    expect(await screen.findByRole('heading', { name: 'Payments', level: 1 })).toBeInTheDocument();
    const creds = { email: 'ops@merchant.example', password: PASSWORD };
    expect(bodies(calls, '/v1/auth/login')).toEqual([creds, { ...creds, webauthn: ASSERTION_JSON }]);
  });

  it('explains a used recovery code and can go back', async () => {
    const user = userEvent.setup();
    mockFetch({
      'GET /v1/auth/session': NO_SESSION,
      'POST /v1/auth/login': (r) =>
        (r.body as { recovery_code?: string }).recovery_code
          ? { status: 401, body: { error: { type: 'authentication_error', code: 'authentication_failed', param: 'recovery_code', message: 'no' } } }
          : mfaRequired(['totp', 'recovery_code']),
    });
    renderApp('/login');
    await passwordStep(user);
    await user.click(await screen.findByRole('button', { name: 'Use a recovery code' }));
    await user.type(screen.getByLabelText(/^Recovery code/), 'ABCD-EFGH-JKMN-PQRS');
    await user.click(screen.getByRole('button', { name: 'Verify and sign in' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('That recovery code did not work.');
    await user.click(screen.getByRole('button', { name: 'Back to sign in' }));
    expect(screen.getByLabelText(/^Email/)).toHaveValue('ops@merchant.example');
    expect(screen.getByLabelText(/^Password/)).toHaveValue('');
  });
});

describe('Forgot password', () => {
  const ask = async (response: { status: number; body?: unknown }) => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ 'GET /v1/auth/session': NO_SESSION, 'POST /v1/auth/password/forgot': response });
    renderApp('/login');
    await user.click(await screen.findByRole('link', { name: 'Forgot your password?' }));
    await screen.findByRole('heading', { name: 'Reset your password' });
    await user.type(screen.getByLabelText(/^Email/), 'ops@merchant.example');
    await user.click(screen.getByRole('button', { name: 'Send reset link' }));
    return calls;
  };

  it('answers the same whether or not the account exists', async () => {
    const calls = await ask({ status: 202, body: {} });
    expect(await screen.findByText('If an account exists for that address, we have sent a link. It expires in 30 minutes.')).toHaveAttribute('role', 'status');
    expect(bodies(calls, '/v1/auth/password/forgot')).toEqual([{ email: 'ops@merchant.example' }]);
  });

  it('says so when the server cannot send e-mail', async () => {
    await ask({ status: 503, body: { error: { type: 'api_error', code: 'service_unavailable', message: 'x' } } });
    expect(await screen.findByRole('alert')).toHaveTextContent('Password reset by e-mail is not set up on this server. Ask an administrator of your account.');
  });

  it('says so when rate limited', async () => {
    await ask({ status: 429, body: { error: { type: 'rate_limit_error', code: 'rate_limited', message: 'x' } } });
    expect(await screen.findByRole('alert')).toHaveTextContent('Too many reset requests.');
  });
});

describe('Reset password', () => {
  beforeEach(() => window.history.replaceState(null, '', '/dashboard/reset-password#token=tok_reset'));

  async function choose(user: ReturnType<typeof userEvent.setup>, confirm = PASSWORD) {
    await user.type(await screen.findByLabelText(/^New password/), PASSWORD);
    await user.type(screen.getByLabelText(/^Confirm new password/), confirm);
    await user.click(screen.getByRole('button', { name: 'Set new password' }));
  }

  it('takes the token out of the address bar, asks for the second factor and returns to sign-in', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      'GET /v1/auth/session': NO_SESSION,
      'POST /v1/auth/password/reset': (r) => {
        const code = (r.body as { totp_code?: string }).totp_code;
        if (!code) return mfaRequired(['totp', 'recovery_code']);
        return code === '123456' ? { status: 204 } : invalid('totp_code', 'invalid code');
      },
    });
    renderApp('/reset-password');
    await screen.findByLabelText(/^New password/);
    expect(window.location.hash).toBe('');
    await choose(user);
    const code = await screen.findByLabelText(/^Authenticator code/);
    await user.type(code, '000000{Enter}');
    expect(await screen.findByRole('alert')).toHaveTextContent('That code did not work.');
    await user.clear(code);
    await user.type(code, '123456{Enter}');
    expect(await screen.findByText('Your password has been reset. Sign in with your new password.')).toHaveAttribute('role', 'status');
    expect(screen.getByRole('button', { name: 'Sign in' })).toBeInTheDocument();
    expect(bodies(calls, '/v1/auth/password/reset').at(-1)).toEqual({ token: 'tok_reset', password: PASSWORD, totp_code: '123456' });
  });

  it('checks the confirmation first, then shows the policy refusal on the field', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ 'GET /v1/auth/session': NO_SESSION, 'POST /v1/auth/password/reset': invalid('password', 'this password is too common') });
    renderApp('/reset-password');
    await choose(user, 'something else');
    expect(screen.getByRole('alert')).toHaveTextContent('The passwords do not match.');
    expect(bodies(calls, '/v1/auth/password/reset')).toEqual([]);
    await user.clear(screen.getByLabelText(/^Confirm new password/));
    await user.type(screen.getByLabelText(/^Confirm new password/), PASSWORD);
    await user.click(screen.getByRole('button', { name: 'Set new password' }));
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('this password is too common'));
    expect(screen.getByLabelText(/^New password/)).toHaveAttribute('aria-invalid', 'true');
  });

  it('offers a new link when the token is used, expired or missing', async () => {
    const user = userEvent.setup();
    mockFetch({ 'GET /v1/auth/session': NO_SESSION, 'POST /v1/auth/password/reset': invalid('token', 'x') });
    const { unmount } = renderApp('/reset-password');
    await choose(user);
    expect(await screen.findByRole('alert')).toHaveTextContent('expired or was already used');
    expect(screen.getByRole('link', { name: 'Ask for a new link' })).toHaveAttribute('href', '/forgot-password');
    unmount();
    renderApp('/reset-password'); // the fragment is gone by now
    expect(await screen.findByRole('alert')).toHaveTextContent('This reset link is incomplete.');
  });
});

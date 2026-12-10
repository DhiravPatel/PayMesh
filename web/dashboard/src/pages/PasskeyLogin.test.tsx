import { afterEach, describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
// Load the lazy pages up front, so the first query does not also wait for their import.
import './Gates';
import './Login';
import './payments/PaymentsList';
import { ASSERTION_CREDENTIAL, ASSERTION_JSON, EMPTY_LIST, SESSION, b64u, base64OfChallenge, buf, mockFetch, mockWebAuthn, renderApp, unmockWebAuthn } from '../test/utils';
import type { Handler } from '../test/utils';

const NO_SESSION = { status: 401, body: { error: { type: 'authentication_error', code: 'authentication_failed', message: 'no session' } } };
const OPTIONS = { publicKey: { challenge: b64u('pk-challenge'), rpId: 'localhost', timeout: 300000, userVerification: 'required', allowCredentials: [] } };
const DASHBOARD: Record<string, Handler> = { 'GET /v1/payments': { body: EMPTY_LIST }, 'GET /v1/admin/connections': { body: EMPTY_LIST } };
/** A passkey answers with the account's user handle. */
const PASSKEY_CREDENTIAL = { ...ASSERTION_CREDENTIAL, authenticatorAttachment: 'platform', response: { ...ASSERTION_CREDENTIAL.response, userHandle: buf('handle-1') } };
const PASSKEY_JSON = { ...ASSERTION_JSON, authenticatorAttachment: 'platform', response: { ...ASSERTION_JSON.response, userHandle: b64u('handle-1') } };
const passkeyButton = () => screen.findByRole('button', { name: 'Sign in with a passkey' });

afterEach(() => unmockWebAuthn());

describe('Sign-in with a passkey', () => {
  it('signs in and opens the page the user asked for', async () => {
    const user = userEvent.setup();
    const { get } = mockWebAuthn({ get: async () => PASSKEY_CREDENTIAL });
    const { calls } = mockFetch({
      ...DASHBOARD,
      'GET /v1/auth/session': NO_SESSION,
      'POST /v1/auth/passkey/options': { body: OPTIONS },
      'POST /v1/auth/passkey/login': { body: { ...SESSION, user: { ...SESSION.user, mfa_enabled: true }, mfa_verified: true } },
    });
    renderApp('/payments');
    await user.click(await passkeyButton());
    expect(await screen.findByRole('heading', { name: 'Payments', level: 1 })).toBeInTheDocument();
    const posts = calls.filter((c) => c.method === 'POST');
    expect(posts.map((c) => c.url.pathname)).toEqual(['/v1/auth/passkey/options', '/v1/auth/passkey/login']);
    expect(posts.map((c) => c.body)).toEqual([{}, { credential: PASSKEY_JSON }]);
    expect(get).toHaveBeenCalledTimes(1);
    expect(base64OfChallenge(get)).toEqual([b64u('pk-challenge')]);
    const { publicKey } = (get.mock.calls as unknown[][])[0]![0] as { publicKey: PublicKeyCredentialRequestOptions };
    expect(publicKey.userVerification).toBe('required');
    expect(publicKey.allowCredentials).toEqual([]);
  });

  it('continues to the password-change gate like the password sign-in', async () => {
    const user = userEvent.setup();
    mockWebAuthn({ get: async () => PASSKEY_CREDENTIAL });
    mockFetch({
      ...DASHBOARD,
      'GET /v1/auth/session': NO_SESSION,
      'POST /v1/auth/passkey/options': { body: OPTIONS },
      'POST /v1/auth/passkey/login': { body: { ...SESSION, password_change_required: true } },
    });
    renderApp('/login');
    await user.click(await passkeyButton());
    expect(await screen.findByRole('heading', { name: 'Choose a new password' })).toBeInTheDocument();
  });

  it('says so when the passkey cannot sign in', async () => {
    const user = userEvent.setup();
    mockWebAuthn({ get: async () => PASSKEY_CREDENTIAL });
    mockFetch({
      'GET /v1/auth/session': NO_SESSION,
      'POST /v1/auth/passkey/options': { body: OPTIONS },
      'POST /v1/auth/passkey/login': {
        status: 401,
        body: { error: { type: 'authentication_error', code: 'authentication_failed', message: 'this passkey could not sign you in' } },
      },
    });
    renderApp('/login');
    await user.click(await passkeyButton());
    expect(await screen.findByRole('alert')).toHaveTextContent('This passkey could not sign you in.');
    expect(screen.getByRole('button', { name: 'Sign in with a passkey' })).toBeEnabled();
    expect(screen.getByRole('button', { name: 'Sign in' })).toBeEnabled();
  });

  it('stays on the page without an error when the prompt is cancelled', async () => {
    const user = userEvent.setup();
    const { get } = mockWebAuthn({
      get: async () => {
        throw new DOMException('x', 'NotAllowedError');
      },
    });
    const { calls } = mockFetch({ 'GET /v1/auth/session': NO_SESSION, 'POST /v1/auth/passkey/options': { body: OPTIONS } });
    renderApp('/login');
    await user.click(await passkeyButton());
    await waitFor(() => expect(get).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.getByRole('button', { name: 'Sign in with a passkey' })).toBeEnabled());
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(calls.some((c) => c.url.pathname === '/v1/auth/passkey/login')).toBe(false);
    expect(screen.getByRole('heading', { name: 'Sign in to your dashboard' })).toBeInTheDocument();
  });

  it('is not offered without WebAuthn', async () => {
    mockFetch({ 'GET /v1/auth/session': NO_SESSION });
    renderApp('/login');
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Sign in with a passkey' })).not.toBeInTheDocument();
    expect(screen.queryByText('or')).not.toBeInTheDocument();
  });
});

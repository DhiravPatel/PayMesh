import { beforeEach, describe, expect, it } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { mockFetch, renderApp } from '../test/utils';

const NO_SESSION = { status: 401, body: { error: { type: 'authentication_error', code: 'authentication_failed', message: 'no session' } } };

describe('Accept invitation with an existing account', () => {
  beforeEach(() => {
    window.history.replaceState(null, '', '/dashboard/accept-invite#token=tok_mfa');
  });

  it('asks for the authenticator code when the account has two-factor authentication', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      'GET /v1/auth/session': NO_SESSION,
      'POST /v1/auth/invitations/accept': (req) => {
        const b = req.body as { totp_code?: string };
        if (!b.totp_code) {
          return { status: 401, body: { error: { type: 'authentication_error', code: 'mfa_required', param: 'totp_code', message: 'enter the code' } } };
        }
        return { status: 204 };
      },
    });
    renderApp('/accept-invite');

    await user.click(await screen.findByRole('button', { name: 'I already have a PayMesh account' }));
    const current = screen.getByLabelText(/^Current password/);
    await user.click(screen.getByRole('button', { name: 'Show password' }));
    expect(current).toHaveAttribute('type', 'text');
    await user.type(current, 'my existing password');
    await user.click(screen.getByRole('button', { name: 'Accept invitation' }));

    await user.type(await screen.findByLabelText(/^Authenticator code/), '123456');
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Accept invitation' }));

    expect(await screen.findByText(/You have joined the account/)).toBeInTheDocument();
    const accept = calls.filter((c) => c.url.pathname === '/v1/auth/invitations/accept');
    expect(accept.map((c) => c.body)).toEqual([
      { token: 'tok_mfa', password: 'my existing password' },
      { token: 'tok_mfa', password: 'my existing password', totp_code: '123456' },
    ]);
  });

  it('shows a strength meter and the policy message for a new password', async () => {
    const user = userEvent.setup();
    mockFetch({
      'GET /v1/auth/session': NO_SESSION,
      'POST /v1/auth/invitations/accept': {
        status: 400,
        body: { error: { type: 'invalid_request_error', code: 'invalid_request', param: 'password', message: 'password must not contain your e-mail address or be based on its name' } },
      },
    });
    renderApp('/accept-invite');
    const pw = await screen.findByLabelText(/^New password/);
    await user.type(pw, 'jane.doe.2026!');
    expect(screen.getByText(/14\/128 characters/)).toBeInTheDocument();
    await user.type(screen.getByLabelText(/^Confirm password/), 'jane.doe.2026!');
    await user.click(screen.getByRole('button', { name: 'Set password' }));
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('password must not contain your e-mail address');
    expect(alert).not.toHaveTextContent('If you already have a PayMesh account');
  });
});

import { beforeEach, describe, expect, it } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { mockFetch, renderApp } from '../test/utils';

const NO_SESSION = { status: 401, body: { error: { type: 'authentication_error', code: 'authentication_failed', message: 'no session' } } };
const INVALID_TOKEN = {
  status: 400,
  body: { error: { type: 'invalid_request_error', code: 'invalid_request', message: 'the invitation link is invalid or has expired', param: 'token' } },
};

describe('Accept invitation', () => {
  beforeEach(() => {
    window.history.replaceState(null, '', '/dashboard/accept-invite#token=tok_123');
  });

  it('lets someone with a PayMesh account confirm with the current password', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      'GET /v1/auth/session': NO_SESSION,
      'POST /v1/auth/invitations/accept': { status: 204 },
    });
    renderApp('/accept-invite');

    await user.click(await screen.findByRole('button', { name: 'I already have a PayMesh account' }));
    expect(screen.queryByLabelText(/^New password/)).not.toBeInTheDocument();
    const current = screen.getByLabelText(/^Current password/);
    expect(current).toHaveAttribute('autocomplete', 'current-password');
    await user.type(current, 'my existing password');
    await user.click(screen.getByRole('button', { name: 'Accept invitation' }));

    expect(await screen.findByText(/You have joined the account/)).toHaveAttribute('role', 'status');
    const accept = calls.filter((c) => c.url.pathname === '/v1/auth/invitations/accept');
    expect(accept).toHaveLength(1);
    expect(accept[0]!.body).toEqual({ token: 'tok_123', password: 'my existing password' });
    expect(window.location.hash).toBe('');
  });

  it('explains a refused link in either mode without saying whether an account exists', async () => {
    const user = userEvent.setup();
    mockFetch({
      'GET /v1/auth/session': NO_SESSION,
      'POST /v1/auth/invitations/accept': INVALID_TOKEN,
    });
    renderApp('/accept-invite');

    await user.type(await screen.findByLabelText(/^New password/), 'a brand new password');
    await user.type(screen.getByLabelText(/^Confirm password/), 'a brand new password');
    await user.click(screen.getByRole('button', { name: 'Set password' }));
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('the invitation link is invalid or has expired');
    expect(alert).toHaveTextContent('If you already have a PayMesh account');

    await user.click(screen.getByRole('button', { name: 'I already have a PayMesh account' }));
    await user.type(screen.getByLabelText(/^Current password/), 'not my password!');
    await user.click(screen.getByRole('button', { name: 'Accept invitation' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Check your current password');
  });
});

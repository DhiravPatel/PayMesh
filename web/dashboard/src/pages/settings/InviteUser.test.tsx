import { describe, expect, it } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';

describe('Invite user', () => {
  it('explains that the link works with a new or an existing password', async () => {
    const user = userEvent.setup();
    mockFetch({
      'GET /v1/auth/session': { body: SESSION },
      'GET /v1/admin/tenant': { body: {} },
      'GET /v1/admin/connections': { body: EMPTY_LIST },
      'GET /v1/admin/users': { body: EMPTY_LIST },
      'POST /v1/admin/users': {
        status: 201,
        body: {
          id: 'usr_new', object: 'user', email: 'dev@merchant.example', role: 'developer', status: 'invited', mfa_enabled: false,
          created_at: '2026-12-07T08:00:00.000Z', invite_url: 'https://pay.example/dashboard/accept-invite#token=tok_x',
        },
      },
    });
    renderApp('/settings/users');
    await user.click(await screen.findByRole('button', { name: 'Invite user' }));
    await user.type(screen.getByLabelText(/^Email/), 'dev@merchant.example');
    await user.click(screen.getByRole('button', { name: 'Send invitation' }));
    expect(await screen.findByText(/Invitation created for dev@merchant.example/)).toBeInTheDocument();
    const text = (await screen.findByText(/over a channel you trust/)).textContent ?? '';
    expect(text).toContain('The link lets them join as Developer, with a new password, or with their existing PayMesh password if they already have an account.');
    expect(text).not.toContain('choose a password');
    expect(screen.queryByText(/was added to this account/)).not.toBeInTheDocument();
  });

  it('shows no link when the server e-mailed the invitation', async () => {
    const user = userEvent.setup();
    mockFetch({
      'GET /v1/auth/session': { body: SESSION },
      'GET /v1/admin/tenant': { body: {} },
      'GET /v1/admin/connections': { body: EMPTY_LIST },
      'GET /v1/admin/users': { body: EMPTY_LIST },
      'POST /v1/admin/users': {
        status: 201,
        body: {
          id: 'usr_new', object: 'user', email: 'dev@merchant.example', role: 'developer', status: 'invited', mfa_enabled: false,
          created_at: '2026-12-07T08:00:00.000Z', invite_emailed: true,
        },
      },
    });
    renderApp('/settings/users');
    await user.click(await screen.findByRole('button', { name: 'Invite user' }));
    await user.type(screen.getByLabelText(/^Email/), 'dev@merchant.example');
    await user.click(screen.getByRole('button', { name: 'Send invitation' }));
    expect(await screen.findByText(/Invitation e-mailed to dev@merchant.example/)).toBeInTheDocument();
    expect(screen.queryByText(/over a channel you trust/)).not.toBeInTheDocument();
    expect(screen.queryByText(/cannot be shown again/)).not.toBeInTheDocument();
  });
});

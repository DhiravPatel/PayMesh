import { describe, expect, it } from 'vitest';
import { useState } from 'react';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { PasswordField } from './PasswordField';
import { SESSION, EMPTY_LIST, mockFetch, renderApp } from '../test/utils';

function Harness({ meter = false }: { meter?: boolean }) {
  const [v, setV] = useState('');
  return <PasswordField label="New password" meter={meter} value={v} onChange={(e) => setV(e.target.value)} />;
}

describe('PasswordField', () => {
  it('shows and hides the password without losing it', async () => {
    const user = userEvent.setup();
    render(<Harness />);
    const input = screen.getByLabelText(/^New password/);
    expect(input).toHaveAttribute('type', 'password');
    await user.type(input, 'violet anchor');
    const toggle = screen.getByRole('button', { name: 'Show password' });
    expect(toggle).toHaveAttribute('aria-pressed', 'false');
    expect(toggle).toHaveAttribute('aria-controls', input.id);
    await user.click(toggle);
    expect(input).toHaveAttribute('type', 'text');
    expect(input).toHaveValue('violet anchor');
    await user.click(screen.getByRole('button', { name: 'Hide password' }));
    expect(input).toHaveAttribute('type', 'password');
    expect(screen.queryByText(/characters$/)).not.toBeInTheDocument();
  });

  it('meters new passwords with the character count, the 128 limit and passphrase advice', async () => {
    const user = userEvent.setup();
    render(<Harness meter />);
    const input = screen.getByLabelText(/^New password/);
    expect(screen.getByText('0/128 characters')).toBeInTheDocument();
    await user.type(input, 'password1');
    expect(screen.getByText('Too weak')).toBeInTheDocument();
    expect(screen.getByText(/9\/128 characters/)).toBeInTheDocument();
    expect(screen.getByText(/Use at least 12 characters/)).toBeInTheDocument();
    await user.clear(input);
    await user.type(input, 'violet anchor drifting slowly');
    expect(screen.getByText('Strong')).toBeInTheDocument();
    expect(screen.queryByText(/four or more unrelated words/)).not.toBeInTheDocument();
    expect(input.getAttribute('aria-describedby')).toContain('-strength');
  });
});

describe('Change password', () => {
  it('uses toggles and a meter, and shows the server’s policy message', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      'GET /v1/auth/session': { body: SESSION },
      'GET /v1/admin/tenant': { body: {} },
      'GET /v1/admin/connections': { body: EMPTY_LIST },
      'GET /v1/auth/sessions': { body: EMPTY_LIST },
      'POST /v1/auth/password': {
        status: 400,
        body: { error: { type: 'invalid_request_error', code: 'invalid_request', param: 'new_password', message: 'this password is too common; choose a longer passphrase or a generated password' } },
      },
    });
    renderApp('/settings/security');
    await user.type(await screen.findByLabelText(/^Current password/), 'my current password');
    await user.type(screen.getByLabelText(/^New password/), 'Password2025!');
    expect(screen.getByText('Weak')).toBeInTheDocument();
    await user.type(screen.getByLabelText(/^Confirm new password/), 'Password2025!');
    expect(screen.getAllByRole('button', { name: 'Show password' })).toHaveLength(3);
    await user.click(screen.getByRole('button', { name: 'Change password' }));
    expect(await screen.findByText(/this password is too common/)).toBeInTheDocument();
    expect(calls.find((c) => c.url.pathname === '/v1/auth/password')!.body).toEqual({
      current_password: 'my current password',
      new_password: 'Password2025!',
    });
  });
});

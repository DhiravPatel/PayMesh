import { describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { DashboardSession } from '../../api/types';

const CURRENT: DashboardSession = {
  id: 'ses_0000000000000000000000000A',
  object: 'dashboard_session',
  created_at: '2026-12-07T08:00:00.000Z',
  last_seen_at: '2026-12-07T09:00:00.000Z',
  expires_at: '2026-12-07T20:00:00.000Z',
  ip: '198.51.100.7',
  user_agent: 'Firefox',
  current: true,
};
const OTHER: DashboardSession = { ...CURRENT, id: 'ses_0000000000000000000000000B', ip: '203.0.113.9', user_agent: 'curl/8', current: false };

describe('Active sessions', () => {
  it('lists the user’s sessions and signs out another one, never the current one', async () => {
    const user = userEvent.setup();
    let sessions = [CURRENT, OTHER];
    const { calls } = mockFetch({
      'GET /v1/auth/session': { body: SESSION },
      'GET /v1/admin/tenant': { body: {} },
      'GET /v1/admin/connections': { body: EMPTY_LIST },
      'GET /v1/auth/sessions': () => ({ body: { ...EMPTY_LIST, data: sessions } }),
      [`DELETE /v1/auth/sessions/${OTHER.id}`]: () => {
        sessions = [CURRENT];
        return { status: 204 };
      },
    });
    renderApp('/settings/security');
    expect(await screen.findByText('203.0.113.9')).toBeInTheDocument();
    expect(screen.getByText('This session')).toBeInTheDocument();
    const signOut = screen.getAllByRole('button', { name: /^Sign out the session/ });
    expect(signOut).toHaveLength(1);
    await user.click(signOut[0]!);
    await user.click(await screen.findByRole('button', { name: 'Sign out session' }));
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE')).toBe(true));
    const del = calls.find((c) => c.method === 'DELETE')!;
    expect(del.url.pathname).toBe(`/v1/auth/sessions/${OTHER.id}`);
    expect(del.headers.get('X-CSRF-Token')).toBe('csrf-123');
    await waitFor(() => expect(screen.queryByText('203.0.113.9')).not.toBeInTheDocument());
  });
});

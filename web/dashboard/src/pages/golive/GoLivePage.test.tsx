import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';
import { SESSION, mockFetch, renderApp } from '../../test/utils';

const item = (over: Record<string, unknown>) => ({ group: 'providers', title: 'T', status: 'pass', message: 'm', ...over });

const REPORT = {
  object: 'go_live_report', ready: false, status: 'not_ready', passed: 2, warnings: 2, failed: 1,
  checklist_url: 'https://github.com/paymesh/paymesh/blob/main/docs/guides/going-live-checklist.md', checked_at: '2026-12-22T10:00:00.000Z',
  items: [
    item({ id: 'public_url', group: 'instance', title: 'Public address', status: 'fail', message: 'PAYMESH_PUBLIC_BASE_URL is http://localhost:8090.' }),
    item({ id: 'live_connection', title: 'Live provider connection', message: '1 live connection takes payments.', fix: '/providers' }),
    item({
      id: 'connections_checked', title: 'Connection check', status: 'warn', fix: '/providers', message: 'A live connection was enabled without passing its connection check.',
      objects: [
        { id: 'conn_ok', name: 'Stripe main', status: 'pass' },
        { id: 'conn_new', name: 'Razorpay', status: 'warn', detail: 'Still open: payment, refund.' },
      ],
    }),
    item({ id: 'alert_channel', group: 'operations', title: 'Alerts', status: 'warn', message: 'No live alert channel.', fix: '/alerts' }),
    item({ id: 'two_step', group: 'security', title: 'Two-step verification', message: 'Owners and admins must use a second factor.', fix: '/settings/security' }),
  ],
};

describe('Go live', () => {
  it('shows what blocks real payments, what is worth fixing, and where to fix it', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ 'GET /v1/auth/session': { body: SESSION }, 'GET /v1/admin/go_live': { body: REPORT } });
    renderApp('/go-live');
    expect(await screen.findByText(/Not ready for real payments yet: 1 item must be fixed first/)).toBeInTheDocument();

    const providers = screen.getByRole('region', { name: 'Providers' });
    expect(within(providers).getByText('Worth fixing')).toBeInTheDocument();
    // Only the connection that needs work is listed, and it links to its page.
    expect(within(providers).getByRole('link', { name: 'Razorpay' })).toHaveAttribute('href', expect.stringContaining('/providers/conn_new'));
    expect(within(providers).queryByText('Stripe main')).not.toBeInTheDocument();
    // Passing items have no fix link.
    expect(within(providers).getAllByRole('link', { name: 'Open' })).toHaveLength(1);

    const server = screen.getByRole('region', { name: 'This server' });
    expect(within(server).getByText('Must fix')).toBeInTheDocument();
    expect(within(server).queryByRole('link', { name: 'Open' })).not.toBeInTheDocument();
    expect(within(screen.getByRole('region', { name: 'Operations' })).getByRole('link', { name: 'Open' })).toHaveAttribute('href', expect.stringContaining('/alerts'));
    expect(screen.getByRole('link', { name: 'Open the full going-live checklist' })).toHaveAttribute('href', REPORT.checklist_url);

    const before = calls.filter((c) => c.url.pathname === '/v1/admin/go_live').length;
    await user.click(screen.getByRole('button', { name: 'Check again' }));
    await screen.findByRole('button', { name: 'Check again' });
    expect(calls.filter((c) => c.url.pathname === '/v1/admin/go_live').length).toBeGreaterThan(before);
  });

  it('says when everything PayMesh can check is ready', async () => {
    const ready = { ...REPORT, ready: true, status: 'ready', passed: 1, warnings: 0, failed: 0, items: [REPORT.items[1]] };
    mockFetch({ 'GET /v1/auth/session': { body: SESSION }, 'GET /v1/admin/go_live': { body: ready } });
    renderApp('/go-live');
    expect(await screen.findByText(/Everything PayMesh can check is ready/)).toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Security' })).not.toBeInTheDocument();
  });
});

import { readFileSync } from 'node:fs';
import { expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import { ROLES, can } from '../../lib/permissions';
import { exportFormatLabel, exportObjectsLabel } from '../settings/SettingsPage';

const CUSTOMER = { id: 'cus_1', object: 'customer', name: 'Asha', metadata: {}, anonymised: false, created_at: '2026-12-01T05:00:00.000Z', livemode: false };
const EXPORT = {
  id: 'exp_1', object: 'export', objects: ['customer_data'], format: 'json', from: '1970-01-01T00:00:00.000Z', to: '2026-12-10T05:00:00.000Z',
  status: 'queued', pii_included: true, filters: { customer_id: 'cus_1' }, livemode: false, created_at: '2026-12-10T05:00:00.000Z',
};
const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/customers/cus_1': { body: CUSTOMER },
  'GET /v1/customers/cus_1/payment_methods': { body: EMPTY_LIST },
  'GET /v1/subscriptions': { body: EMPTY_LIST },
  'GET /v1/mandates': { body: EMPTY_LIST },
  'GET /v1/payments': { body: EMPTY_LIST },
};
const as = (role: string) => ({ body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme India', role }] } });

it('lets exactly the roles the API allows export customer data, in both modes', () => {
  const golden = JSON.parse(readFileSync('e2e/fixtures/rbac-expectations.json', 'utf8')) as {
    operations: { method: string; path: string; allowed: Record<'live' | 'test', string[]> }[];
  };
  const op = golden.operations.find((o) => o.method === 'POST' && o.path === '/v1/customers/{id}/data_export')!;
  for (const env of ['live', 'test'] as const) {
    expect(ROLES.filter((r) => can(r, 'customers:export_data', env))).toEqual(op.allowed[env]);
  }
});

it('creates the export, says what the file holds and links to the Exports page', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'POST /v1/customers/cus_1/data_export': { status: 201, body: EXPORT } });
  renderApp('/customers/cus_1');
  await user.click(await screen.findByRole('button', { name: 'Export customer data' }));
  const dialog = await screen.findByRole('dialog');
  expect(within(dialog).getByText(/all of this customer’s personal data, in clear, for an access request/)).toBeInTheDocument();
  expect(calls.some((c) => c.method === 'POST')).toBe(false);
  await user.click(within(dialog).getByRole('button', { name: 'Create export' }));

  expect(await within(dialog).findByText('exp_1')).toBeInTheDocument();
  const post = calls.find((c) => c.method === 'POST')!;
  expect(post.url.pathname).toBe('/v1/customers/cus_1/data_export');
  expect(post.body).toEqual({});
  expect(post.headers.get('Idempotency-Key')).toBeTruthy();
  expect(within(dialog).getByRole('link', { name: 'Data export' })).toHaveAttribute('href', '/settings/exports');
  await user.click(within(dialog).getByRole('button', { name: 'Done' }));
  await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
});

it('shows the API error in the dialog', async () => {
  const user = userEvent.setup();
  mockFetch({
    ...base,
    'POST /v1/customers/cus_1/data_export': { status: 403, body: { error: { type: 'permission_error', code: 'permission_denied', message: 'Your role cannot do this.' } } },
  });
  renderApp('/customers/cus_1');
  await user.click(await screen.findByRole('button', { name: 'Export customer data' }));
  const dialog = await screen.findByRole('dialog');
  await user.click(within(dialog).getByRole('button', { name: 'Create export' }));
  expect(await within(dialog).findByRole('alert')).toBeInTheDocument();
  expect(within(dialog).getByRole('button', { name: 'Create export' })).toBeInTheDocument();
});

it.each(['finance', 'admin'])('offers the export to %s', async (role) => {
  mockFetch({ ...base, 'GET /v1/auth/session': as(role) });
  renderApp('/customers/cus_1');
  expect(await screen.findByRole('button', { name: 'Export customer data' })).toBeInTheDocument();
});

it.each(['developer', 'support', 'read_only', 'auditor'])('offers no export to %s', async (role) => {
  mockFetch({ ...base, 'GET /v1/auth/session': as(role) });
  renderApp('/customers/cus_1');
  expect(await screen.findByRole('heading', { name: 'Asha' })).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Export customer data' })).not.toBeInTheDocument();
});

it('labels customer data exports on the Exports page', async () => {
  const completed = { ...EXPORT, status: 'completed', row_count: 12, completed_at: '2026-12-10T05:01:00.000Z' };
  const other = { id: 'exp_2', object: 'export', objects: ['payments', 'refunds'], format: 'jsonl', from: '2026-11-01T00:00:00.000Z', to: '2026-12-01T00:00:00.000Z', status: 'completed', row_count: 3, created_at: '2026-12-09T05:00:00.000Z' };
  mockFetch({ ...base, 'GET /v1/admin/exports': { body: { ...EMPTY_LIST, data: [completed, other] } } });
  const { unmount } = renderApp('/settings/exports');
  const table = await screen.findByRole('table', { name: 'Exports' });
  const rows = within(table).getAllByRole('row');
  const row = rows.find((r) => within(r).queryByText('exp_1'))!;
  expect(within(row).getByText(/Customer data/)).toBeInTheDocument();
  expect(within(row).getByRole('link', { name: 'cus_1' })).toHaveAttribute('href', '/customers/cus_1');
  expect(within(row).getByText('JSON')).toBeInTheDocument();
  expect(within(row).getByText('All time')).toBeInTheDocument();
  expect(within(row).getByRole('button', { name: 'Download' })).toBeInTheDocument();
  expect(within(rows.find((r) => within(r).queryByText('exp_2'))!).getByText('JSON Lines')).toBeInTheDocument();
  unmount();

  // Auditors see exports but cannot read personal data: the server refuses the download.
  mockFetch({ ...base, 'GET /v1/auth/session': as('auditor'), 'GET /v1/admin/exports': { body: { ...EMPTY_LIST, data: [completed, other] } } });
  renderApp('/settings/exports');
  const t2 = await screen.findByRole('table', { name: 'Exports' });
  const r2 = within(t2).getAllByRole('row');
  const cd = r2.find((r) => within(r).queryByText('exp_1'))!;
  expect(within(cd).queryByRole('button', { name: 'Download' })).not.toBeInTheDocument();
  expect(within(cd).getByText('Needs access to personal data')).toBeInTheDocument();
  expect(within(r2.find((r) => within(r).queryByText('exp_2'))!).getByRole('button', { name: 'Download' })).toBeInTheDocument();

  expect(exportObjectsLabel(['customer_data'])).toBe('Customer data');
  expect(exportObjectsLabel(['payments', 'refunds'])).toBe('payments, refunds');
  expect(exportFormatLabel('json')).toBe('JSON');
  expect(exportFormatLabel('csv')).toBe('CSV');
  expect(exportFormatLabel('parquet')).toBe('PARQUET');
});

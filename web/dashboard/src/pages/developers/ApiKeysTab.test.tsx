import { describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';

const TENANT = {
  id: 'ten_A',
  object: 'tenant',
  name: 'Acme India',
  country: 'IN',
  default_currency: 'INR',
  timezone: 'Asia/Kolkata',
  api_version: '2026-12-01',
  settings: {},
  status: 'active',
  created_at: '2026-01-01T00:00:00.000Z',
};

const KEY = {
  id: 'key_1',
  object: 'api_key',
  name: 'Support bot',
  kind: 'restricted',
  environment: 'test',
  status: 'active',
  scopes: ['refunds:write'],
  ip_allowlist: [],
  prefix: 'rk_test_abcd',
  daily_refund_limit: 250000,
  created_at: '2026-11-01T00:00:00.000Z',
};

describe('API keys', () => {
  it('can revoke a rolled key that still works', async () => {
    const rolled = { ...KEY, status: 'expiring', revoked_at: '2099-01-01T00:00:00.000Z' };
    mockFetch({
      'GET /v1/auth/session': { body: SESSION },
      'GET /v1/admin/tenant': { body: TENANT },
      'GET /v1/admin/api_keys': { body: { ...EMPTY_LIST, data: [rolled] } },
    });
    renderApp('/developers/api-keys');
    expect(await screen.findByText(/Works until/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Revoke' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Roll' })).toBeNull();
  });

  it('shows and sets a daily refund limit in minor units (09 §9.3)', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      'GET /v1/auth/session': { body: SESSION },
      'GET /v1/admin/tenant': { body: TENANT },
      'GET /v1/admin/api_keys': { body: { ...EMPTY_LIST, data: [KEY] } },
      'POST /v1/admin/api_keys': { status: 201, body: { ...KEY, id: 'key_2', secret: 'rk_test_secret' } },
    });
    renderApp('/developers/api-keys');
    expect(await screen.findByText('Support bot')).toBeInTheDocument();
    expect(await screen.findByText(/2,500/)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create API key' }));
    await user.type(await screen.findByLabelText(/^Name/), 'Support bot 2');
    const limit = screen.getByLabelText(/^Daily refund limit \(optional, INR\)/);
    await user.type(limit, '25x');
    expect(await screen.findByText(/Enter an amount in INR/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create key' })).toBeDisabled();
    await user.clear(limit);
    await user.type(limit, '2500');
    await user.click(screen.getByRole('button', { name: 'Create key' }));
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true));
    const post = calls.find((c) => c.method === 'POST')!;
    expect(post.body).toMatchObject({ name: 'Support bot 2', kind: 'restricted', daily_refund_limit: 250000 });
  });

  it('edits a key: sends only what changed, and null to remove the limit', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      'GET /v1/auth/session': { body: SESSION },
      'GET /v1/admin/tenant': { body: TENANT },
      'GET /v1/admin/api_keys': { body: { ...EMPTY_LIST, data: [{ ...KEY, ip_allowlist: ['10.0.0.0/24'] }] } },
      'PATCH /v1/admin/api_keys/key_1': { body: { ...KEY, daily_refund_limit: null } },
    });
    renderApp('/developers/api-keys');
    await user.click(await screen.findByRole('button', { name: 'Edit Support bot' }));
    const limit = await screen.findByLabelText(/^Daily refund limit \(INR\)/);
    expect(limit).toHaveValue('2500.00');
    const save = screen.getByRole('button', { name: 'Save changes' });
    expect(save).toBeDisabled(); // nothing changed yet
    await user.clear(limit);
    await user.type(limit, '1000');
    await user.click(save);
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true));
    expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ daily_refund_limit: 100000 });

    await user.click(await screen.findByRole('button', { name: 'Edit Support bot' }));
    await user.clear(await screen.findByLabelText(/^Daily refund limit \(INR\)/));
    await user.clear(screen.getByLabelText(/^IP allowlist/));
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(calls.filter((c) => c.method === 'PATCH')).toHaveLength(2));
    expect(calls.filter((c) => c.method === 'PATCH')[1]!.body).toEqual({ daily_refund_limit: null, ip_allowlist: [] });
  });

  it('offers no edit for a rolled key', async () => {
    mockFetch({
      'GET /v1/auth/session': { body: SESSION },
      'GET /v1/admin/tenant': { body: TENANT },
      'GET /v1/admin/api_keys': { body: { ...EMPTY_LIST, data: [{ ...KEY, status: 'expiring', revoked_at: '2099-01-01T00:00:00.000Z' }] } },
    });
    renderApp('/developers/api-keys');
    expect(await screen.findByText(/Works until/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Edit Support bot' })).toBeNull();
  });
});

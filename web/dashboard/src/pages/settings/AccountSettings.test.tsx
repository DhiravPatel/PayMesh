import { describe, expect, it } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { SESSION, mockFetch, renderApp } from '../../test/utils';
import { parseDomains } from './ReturnDomainsSetting';

const tenantWith = (settings: Record<string, unknown>) => ({
  id: 'ten_A', object: 'tenant', name: 'Acme India', country: 'IN', default_currency: 'INR', timezone: 'Asia/Kolkata', api_version: '2026-12-01',
  settings, status: 'active', created_at: '2026-01-01T00:00:00.000Z',
});

/** An account whose settings are patched like the server does it. */
function mockTenant(initial: Record<string, unknown>, role = 'owner') {
  let settings = initial;
  return mockFetch({
    'GET /v1/auth/session': { body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme India', role }] } },
    'GET /v1/admin/tenant': () => ({ body: tenantWith(settings) }),
    'PATCH /v1/admin/tenant': (req) => {
      settings = { ...settings, ...(req.body as { settings: Record<string, unknown> }).settings };
      return { body: tenantWith(settings) };
    },
  });
}
const patches = (calls: { method: string; body: unknown }[]) => calls.filter((c) => c.method === 'PATCH').map((c) => c.body);

describe('parseDomains', () => {
  it('accepts domains, wildcards, pasted URLs and international names', () => {
    expect(parseDomains(' Shop.Example.com\n*.example.com, https://pay.example.org:8443/done?x=1 shop.example.com\nbücher.example')).toEqual({
      domains: ['shop.example.com', '*.example.com', 'pay.example.org', 'xn--bcher-kva.example'],
      error: null,
    });
    expect(parseDomains('')).toEqual({ domains: [], error: null });
  });
  it.each(['localhost', '10.0.0.1', '*', '*.com.', 'a..b.com', 'shop_example.com', 'foo.*.com'])('refuses %s', (entry) => {
    expect(parseDomains(entry).error).toMatch(/is not a domain/);
  });
  it('limits the list', () => {
    expect(parseDomains(Array.from({ length: 51 }, (_, i) => `s${i}.example.com`).join('\n')).error).toBe('Enter at most 50 domains.');
  });
});

describe('Settings → Account: allowed return domains', () => {
  it('saves a cleaned list and clears it', async () => {
    const user = userEvent.setup();
    const { calls } = mockTenant({ return_url_domains: ['shop.example.com'] });
    renderApp('/settings/tenant');
    const field = await screen.findByLabelText('Allowed return domains', { selector: 'textarea' });
    expect(field).toHaveValue('shop.example.com');
    const save = screen.getByRole('button', { name: 'Save domains' });
    expect(save).toBeDisabled();

    await user.type(field, '{Enter}not a domain');
    await user.click(save);
    expect(await screen.findByRole('alert')).toHaveTextContent('“not” is not a domain.');
    expect(patches(calls)).toEqual([]);

    await user.clear(field);
    await user.type(field, 'https://Shop.example.com/return{Enter}*.example.org');
    await user.click(save);
    await waitFor(() => expect(field).toHaveValue('shop.example.com\n*.example.org'));
    await waitFor(() => expect(save).toBeDisabled());
    await user.clear(field);
    await user.click(save);
    await waitFor(() =>
      expect(patches(calls)).toEqual([{ settings: { return_url_domains: ['shop.example.com', '*.example.org'] } }, { settings: { return_url_domains: [] } }]),
    );
  });
});

describe('Settings → Account: delete inactive customers', () => {
  it('confirms what is erased when turned on or shortened, not when turned off', async () => {
    const user = userEvent.setup();
    const { calls } = mockTenant({});
    renderApp('/settings/tenant');
    const select = await screen.findByLabelText('Delete inactive customers after');
    expect(select).toHaveValue('off');
    await user.selectOptions(select, 'A number of days');
    const days = screen.getByLabelText(/^Days without activity/);
    const save = screen.getByRole('button', { name: 'Save retention' });
    for (const bad of ['29', '3651', '40.5']) {
      await user.clear(days);
      await user.type(days, bad);
      await user.click(save);
      expect(await screen.findByRole('alert')).toHaveTextContent('Enter a whole number of days from 30 to 3650.');
    }
    await user.clear(days);
    await user.type(days, '400');
    await user.click(save);
    let dialog = screen.getByRole('dialog', { name: 'Delete inactive customers' });
    expect(dialog).toHaveTextContent('Erased customer data cannot be restored.');
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(patches(calls)).toEqual([]);
    await user.click(save);
    dialog = screen.getByRole('dialog', { name: 'Delete inactive customers' });
    await user.click(within(dialog).getByRole('button', { name: 'Turn on deletion' }));
    await waitFor(() => expect(patches(calls)).toEqual([{ settings: { customer_retention_days: 400 } }]));
    await waitFor(() => expect(save).toBeDisabled());

    await user.selectOptions(select, 'Off (keep until deleted by hand)');
    await user.click(save);
    await waitFor(() => expect(patches(calls)).toHaveLength(2));
    expect(patches(calls)[1]).toEqual({ settings: { customer_retention_days: 0 } });
  });
});

it.each(['admin', 'developer'])('the owner-only account settings are read-only for %s', async (role) => {
  mockTenant({ return_url_domains: ['shop.example.com'], customer_retention_days: 365 }, role);
  renderApp('/settings/tenant');
  expect(await screen.findByLabelText('Allowed return domains', { selector: 'textarea' })).toBeDisabled();
  expect(screen.getByLabelText('Delete inactive customers after')).toBeDisabled();
  expect(screen.getByLabelText(/^Days without activity/)).toHaveValue(365);
  expect(screen.queryByRole('button', { name: 'Save domains' })).not.toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Save retention' })).not.toBeInTheDocument();
});

describe('Settings → Account', () => {
  it('sends only what changed, null for a removed setting, and keeps edits when another setting is saved', async () => {
    const user = userEvent.setup();
    const { calls } = mockTenant({ email_receipts: false, decline_as_error: true, return_url_domains: ['shop.example.com'] });
    renderApp('/settings/tenant');
    const name = await screen.findByLabelText(/Account name/);
    expect(screen.getByRole('button', { name: 'Save settings' })).toBeDisabled();
    await user.clear(name);
    await user.type(name, 'Acme');
    fireEvent.change(screen.getByLabelText(/Advanced settings/), { target: { value: '{"email_receipts": false, "return_url_domains": ["shop.example.com"]}' } });
    await user.click(screen.getByRole('button', { name: 'Turn on: Receipts by e-mail' }));
    await screen.findByRole('button', { name: 'Turn off: Receipts by e-mail' });
    expect(name).toHaveValue('Acme');
    await user.click(screen.getByRole('button', { name: 'Save settings' }));
    await waitFor(() => expect(patches(calls)).toHaveLength(2));
    expect(patches(calls)[1]).toEqual({ name: 'Acme', settings: { decline_as_error: null } });
  });
});

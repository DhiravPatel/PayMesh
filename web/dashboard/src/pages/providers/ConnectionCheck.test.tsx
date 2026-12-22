import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';

const connection = (over: Record<string, unknown> = {}) => ({
  id: 'conn_rzp', object: 'provider_connection', provider: 'razorpay', display_name: 'Razorpay', environment: 'test', status: 'active',
  enabled_methods: ['card'], currencies: ['INR'], limits: {}, fees: [], settings: {}, allow_experimental: false, credential_fingerprint: 'abcd1234',
  webhook_url: 'https://pm.example/hooks/razorpay/conn_rzp', adapter: { code: 'razorpay', version: '1.0.0', maturity: 'sandbox_verified' },
  created_at: '2026-11-01T00:00:00.000Z', updated_at: '2026-11-01T00:00:00.000Z', ...over,
});

const CHECK = {
  object: 'connection_verification', connection_id: 'conn_rzp', verified: false, livemode: false,
  checks: [
    { name: 'credentials', status: 'passed' },
    { name: 'payment', status: 'passed', passed_at: '2026-12-01T10:00:00.000Z', payment_id: 'pay_1' },
    { name: 'webhook', status: 'failed', message: 'The webhook never arrived.' },
    { name: 'status_lookup', status: 'pending', message: 'm' },
    { name: 'refund', status: 'pending', message: 'm' },
  ],
};

const routes = (c: ReturnType<typeof connection>) => ({
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: { ...EMPTY_LIST, data: [c] } },
  'GET /v1/admin/connections/conn_rzp': { body: c },
  'GET /v1/admin/connections/conn_rzp/health': { body: { connection_id: 'conn_rzp', methods: [] } },
  'GET /v1/admin/connections/conn_rzp/verification': { body: CHECK },
  'POST /v1/admin/connections/conn_rzp/test_payment': { status: 201, body: { id: 'cs_1', url: 'https://pm.example/checkout/cs_1?client_secret=x' } },
  'POST /v1/payments/pay_1/sync': { body: { id: 'pay_1' } },
});

describe('Connection check', () => {
  it('shows what is proved, what to do next, and opens a test payment with the test card', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(routes(connection()));
    renderApp('/providers/conn_rzp');
    const check = await screen.findByRole('region', { name: 'Connection check' });
    expect(await within(check).findByText('The webhook never arrived.')).toBeInTheDocument();
    expect(within(check).getByRole('link', { name: 'View payment' })).toHaveAttribute('href', expect.stringContaining('/payments/pay_1'));
    expect(within(check).getByRole('link', { name: 'Open the payment to refund it' })).toBeInTheDocument();
    await user.click(within(check).getByRole('button', { name: 'Ask the provider now' }));
    expect(calls.some((c) => c.url.pathname === '/v1/payments/pay_1/sync')).toBe(true);

    await user.click(within(check).getByRole('button', { name: 'Make a test payment' }));
    const dialog = await screen.findByRole('dialog', { name: 'Make a test payment' });
    expect(within(dialog).getByText(/4100 2800 0000 1007/)).toBeInTheDocument();
    expect(within(dialog).queryByText(/real money/)).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Continue' }));
    expect(await within(dialog).findByRole('link', { name: 'Open the payment page' })).toHaveAttribute('href', 'https://pm.example/checkout/cs_1?client_secret=x');
    expect(calls.find((c) => c.url.pathname.endsWith('/test_payment'))!.body).toEqual({ amount: 10000, currency: 'INR' });
  });

  it('warns about an unproven live connection, and shows no test card for it', async () => {
    const user = userEvent.setup();
    const c = connection({ environment: 'live', status: 'disabled_for_new_payments' });
    const { calls } = mockFetch({ ...routes(c), 'POST /v1/admin/connections/conn_rzp/enable': { body: { ...c, status: 'active' } } });
    renderApp('/providers/conn_rzp');
    const check = await screen.findByRole('region', { name: 'Connection check' });
    expect(await within(check).findByText(/Customers cannot use it yet/)).toBeInTheDocument();
    await user.click(within(check).getByRole('button', { name: 'Make a test payment' }));
    const dialog = await screen.findByRole('dialog', { name: 'Make a test payment' });
    expect(within(dialog).getByText(/This takes real money/)).toBeInTheDocument();
    expect(within(dialog).queryByText(/4100 2800/)).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    await user.click(screen.getByRole('button', { name: 'Enable' }));
    const confirm = await screen.findByRole('dialog', { name: 'Enable connection' });
    expect(within(confirm).getByText(/customers cannot use it yet/)).toBeInTheDocument();
    const go = within(confirm).getByRole('button', { name: 'Enable connection' });
    expect(go).toBeDisabled();
    await user.click(within(confirm).getByLabelText(/Enable it anyway/));
    await user.type(within(confirm).getByLabelText(/Why customers may use it now/), 'short');
    expect(go).toBeDisabled();
    await user.type(within(confirm).getByLabelText(/Why customers may use it now/), ' but tested by hand');
    await user.click(go);
    expect(calls.find((c) => c.url.pathname.endsWith('/enable'))!.body).toEqual({ skip_check: true, skip_check_reason: 'short but tested by hand' });
  });

  it('edits the settings in fields and sends only what changed', async () => {
    const user = userEvent.setup();
    const c = connection({ settings: { mode: 'sdk', phone: '9999999999', odd: 1 } });
    const schema = { type: 'object', properties: { mode: { type: 'string', enum: ['hosted', 'sdk'] }, phone: { type: 'string' }, note: { type: 'string' } } };
    const { calls } = mockFetch({
      ...routes(c),
      'GET /v1/admin/adapters': { body: { object: 'list', data: [{ object: 'adapter', code: 'razorpay', display_name: 'Razorpay', version: '1', maturity: 'sandbox_verified', docs_url: '', credentials: [], settings_schema: schema, methods: [], currencies: ['INR'], live_allowed: true }] } },
      'PATCH /v1/admin/connections/conn_rzp': { body: c },
    });
    renderApp('/providers/conn_rzp');
    await user.click(await screen.findByRole('button', { name: 'Settings' }));
    const dialog = await screen.findByRole('dialog', { name: 'Settings' });
    await user.clear(within(dialog).getByLabelText(/Phone/));
    await user.type(within(dialog).getByLabelText(/Note/), 'hi');
    await user.click(within(dialog).getByRole('button', { name: 'Save settings' }));
    expect(await screen.findByText('Settings saved.')).toBeInTheDocument();
    expect(calls.find((x) => x.method === 'PATCH')!.body).toEqual({ settings: { phone: null, note: 'hi' } });
  });
});

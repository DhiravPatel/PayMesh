import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';
import { SESSION, mockFetch, renderApp } from '../../test/utils';

const adapter = (over: Record<string, unknown> = {}) => ({
  object: 'adapter', code: 'razorpay', display_name: 'Razorpay', version: '1.0.0', maturity: 'sandbox_verified', docs_url: '',
  credentials: [], settings_schema: { type: 'object', properties: {} }, methods: [], currencies: ['INR'], live_allowed: true, ...over,
});

describe('Add connection: provider step', () => {
  it('marks plugins and says when one is down', async () => {
    mockFetch({
      'GET /v1/auth/session': { body: SESSION },
      'GET /v1/admin/adapters': {
        body: {
          object: 'list',
          data: [
            adapter(),
            adapter({ code: 'demopay', display_name: 'DemoPay', plugin: { kind: 'launched', state: 'up', since: '2026-12-09T10:00:00Z', restarts: 0 } }),
            adapter({ code: 'zetapay', display_name: 'ZetaPay', plugin: { kind: 'socket', state: 'down', since: '2026-12-09T10:00:00Z', restarts: 3 } }),
          ],
        },
      },
    });
    renderApp('/providers/new');
    const builtin = (await screen.findByText('Razorpay')).closest('label')!;
    expect(within(builtin).queryByText(/Plugin/)).not.toBeInTheDocument();
    const up = screen.getByText('DemoPay').closest('label')!;
    expect(within(up).getByText('Plugin up')).toBeInTheDocument();
    expect(within(up).queryByText(/cannot take payments/)).not.toBeInTheDocument();
    const down = screen.getByText('ZetaPay').closest('label')!;
    expect(within(down).getByText('Plugin down')).toBeInTheDocument();
    expect(within(down).getByText(/cannot take payments until it is back/)).toBeInTheDocument();
  });

  it('links adapter docs only when docs_url is an https URL', async () => {
    mockFetch({
      'GET /v1/auth/session': { body: SESSION },
      'GET /v1/admin/adapters': {
        body: {
          object: 'list',
          data: [
            adapter({ docs_url: 'https://razorpay.com/docs/api/' }),
            adapter({ code: 'evilpay', display_name: 'EvilPay', docs_url: 'javascript:alert(document.cookie)' }),
            adapter({ code: 'oldpay', display_name: 'OldPay', docs_url: 'http://docs.oldpay.example/' }),
          ],
        },
      },
    });
    renderApp('/providers/new');
    const safe = (await screen.findByText('Razorpay')).closest('label')!;
    expect(within(safe).getByRole('link', { name: 'Adapter docs' })).toHaveAttribute('href', 'https://razorpay.com/docs/api/');
    for (const name of ['EvilPay', 'OldPay']) {
      const row = screen.getByText(name).closest('label')!;
      expect(within(row).queryByRole('link', { name: 'Adapter docs' })).not.toBeInTheDocument();
    }
  });
});

const ADYEN = adapter({
  code: 'adyen', display_name: 'Adyen', currencies: ['EUR'], setup: ['Add the webhook URL.', 'Create the HMAC key.'], webhook_events: ['AUTHORISATION', 'REFUND'],
  methods: [{ type: 'card', flows: [], verified: true }],
  credentials: [
    { name: 'client_key', label: 'Client key', secret: false, optional: false, help: 'Developers > API credentials.', prefixes: ['test_'] },
    { name: 'hmac_key', label: 'HMAC key', secret: true, optional: false, webhook: true, after_webhook: true },
  ],
  settings_schema: {
    type: 'object',
    required: ['merchant_account'],
    properties: { merchant_account: { type: 'string', description: 'The account name.' }, capture_mode: { type: 'string', enum: ['automatic', 'manual'], default: 'automatic' } },
  },
});

describe('Add connection: what the provider needs', () => {
  it('explains the keys, asks for settings in fields, and takes the webhook secret at the end', async () => {
    const user = userEvent.setup();
    const created = {
      id: 'conn_ady', object: 'provider_connection', provider: 'adyen', display_name: 'Adyen', environment: 'test', status: 'active', enabled_methods: ['card'],
      currencies: ['EUR'], limits: {}, fees: [], settings: {}, allow_experimental: false, credential_fingerprint: 'ab', credential_fields: ['client_key'],
      webhook_url: 'http://localhost:8080/hooks/adyen/conn_ady', adapter: { code: 'adyen', version: '1.0.0', maturity: 'sandbox_verified' },
      created_at: '2026-11-01T00:00:00.000Z', updated_at: '2026-11-01T00:00:00.000Z',
    };
    const { calls } = mockFetch({
      'GET /v1/auth/session': { body: SESSION },
      'GET /v1/admin/adapters': { body: { object: 'list', data: [ADYEN] } },
      'POST /v1/admin/connections': { status: 201, body: created },
      'POST /v1/admin/connections/conn_ady/rotate_credentials': { body: { ...created, credential_fields: ['client_key', 'hmac_key'] } },
    });
    renderApp('/providers/new');
    await user.click(await screen.findByRole('radio', { name: /Adyen/ }));
    await user.click(screen.getByRole('button', { name: 'Continue' }));

    const key = await screen.findByLabelText(/Client key/);
    expect(screen.getByText(/Developers > API credentials/)).toBeInTheDocument();
    expect(screen.queryByLabelText(/HMAC key/)).not.toBeInTheDocument();
    await user.type(key, 'live_abc');
    expect(screen.getByText('Must begin with test_ on this connection')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    expect(screen.getByText('Check the marked credentials.')).toBeInTheDocument();
    await user.clear(key);
    await user.type(key, ' test_abc ');

    for (let i = 0; i < 4 && !screen.queryByLabelText(/Merchant account/); i++) await user.click(screen.getByRole('button', { name: 'Continue' }));
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    expect(screen.getByLabelText(/Merchant account/)).toBeInvalid(); // a required setting holds the step
    await user.type(screen.getByLabelText(/Merchant account/), 'ShopECOM');
    await user.selectOptions(screen.getByLabelText(/Capture mode/), 'manual');
    for (let i = 0; i < 4 && !screen.queryByRole('button', { name: 'Create connection' }); i++) await user.click(screen.getByRole('button', { name: 'Continue' }));
    await user.click(screen.getByRole('button', { name: 'Create connection' }));

    expect(await screen.findByText('Create the HMAC key.')).toBeInTheDocument();
    expect(calls.find((c) => c.url.pathname === '/v1/admin/connections' && c.method === 'POST')!.body).toMatchObject({
      credentials: { client_key: 'test_abc' }, settings: { merchant_account: 'ShopECOM', capture_mode: 'manual' },
    });
    expect(screen.getByText('AUTHORISATION')).toBeInTheDocument();
    expect(screen.getByText(/Providers cannot reach this address/)).toBeInTheDocument();
    await user.type(screen.getByLabelText(/HMAC key/), 'AB CDEF ');
    await user.click(screen.getByRole('button', { name: 'Save webhook secret' }));
    expect(await screen.findByText('Webhook secret saved.')).toBeInTheDocument();
    expect(screen.queryByRole('form', { name: 'Webhook secret' })).not.toBeInTheDocument();
    expect(calls.find((c) => c.url.pathname.endsWith('/rotate_credentials'))!.body).toMatchObject({ credentials: { hmac_key: 'AB CDEF' } });
  });
});

import { describe, expect, it } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../test/utils';
import type { Payment, Timeline } from '../api/types';

const PAYMENT: Payment = {
  id: 'pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4',
  object: 'payment',
  order_id: 'order_12345',
  amount: 250000,
  currency: 'INR',
  status: 'succeeded',
  outcome_uncertain: false,
  payment_method: { type: 'upi', upi: { flow: 'intent', payer_vpa_masked: 'cu****@okbank' } },
  capture_method: 'automatic',
  provider: 'cashfree',
  connection_id: 'conn_cf',
  amount_captured: 250000,
  amount_capturable: 0,
  amount_refunded: 50000,
  amount_refund_pending: 0,
  refund_status: 'partial',
  late_success: false,
  created_at: '2026-11-29T07:00:00.000Z',
  updated_at: '2026-11-29T07:00:13.105Z',
  livemode: false,
  metadata: {},
  attempts: [
    {
      id: 'att_1',
      object: 'payment_attempt',
      sequence: 1,
      provider: 'cashfree',
      connection_id: 'conn_cf',
      status: 'succeeded',
      reached_provider: 'yes',
      reached_customer: true,
      provider_reference: 'pm_ref_1',
      created_at: '2026-11-29T07:00:00.020Z',
    },
  ],
};

const TIMELINE: Timeline = {
  payment_id: PAYMENT.id,
  entries: [
    { at: '2026-11-29T07:00:00.012Z', kind: 'routing', message: 'policy default-india v7, rule "upi", candidates: Cashfree, Razorpay; PayU excluded (breaker open)', details: {} },
    { at: '2026-11-29T07:00:00.020Z', kind: 'attempt', attempt_id: 'att_1', message: 'request sent (ref att_1)', details: {} },
    { at: '2026-11-29T07:00:08.020Z', kind: 'attempt', attempt_id: 'att_1', message: 'TIMEOUT after request written → outcome unknown', details: {} },
    {
      at: '2026-11-29T07:00:08.021Z',
      kind: 'failover',
      message: 'not allowed: attempt 1 outcome unknown',
      details: { decision: 'WAIT_AND_RESOLVE', reason: 'outcome_unknown' },
    },
    { at: '2026-11-29T07:00:13.100Z', kind: 'inquiry', attempt_id: 'att_1', message: 'Cashfree order status: PAID', details: { raw_status: 'PAID' } },
  ],
};

const CONNECTIONS = {
  ...EMPTY_LIST,
  data: [
    {
      id: 'conn_cf',
      object: 'provider_connection',
      provider: 'cashfree',
      display_name: 'Cashfree primary',
      environment: 'test',
      status: 'active',
      enabled_methods: ['upi'],
      currencies: ['INR'],
      limits: {},
      fees: [],
      settings: {},
      allow_experimental: false,
      credential_fingerprint: 'abcd1234',
      webhook_url: 'https://pm.example/hooks/cashfree/conn_cf',
      adapter: { code: 'cashfree', version: '1.0.0', maturity: 'sandbox_verified' },
      created_at: '2026-11-01T00:00:00.000Z',
      updated_at: '2026-11-01T00:00:00.000Z',
    },
  ],
};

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

const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: CONNECTIONS },
  'GET /v1/admin/tenant': { body: TENANT },
};

describe('Login', () => {
  it('asks for TOTP on mfa_required, then signs in and lands on the requested page', async () => {
    const user = userEvent.setup();
    let attempts = 0;
    const { calls } = mockFetch({
      'GET /v1/auth/session': { status: 401, body: { error: { type: 'authentication_error', code: 'authentication_failed', message: 'no session' } } },
      'POST /v1/auth/login': (req) => {
        attempts++;
        const b = req.body as { totp_code?: string };
        if (!b.totp_code) return { status: 401, body: { error: { type: 'authentication_error', code: 'mfa_required', message: 'MFA required' } } };
        return { body: SESSION };
      },
      'GET /v1/payments': { body: EMPTY_LIST },
      'GET /v1/admin/connections': { body: CONNECTIONS },
      'GET /v1/admin/tenant': { body: TENANT },
    });
    renderApp('/payments');

    await user.type(await screen.findByLabelText(/Email/), 'ops@merchant.example');
    await user.type(screen.getByLabelText(/Password/), 'correct horse battery');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));

    const totp = await screen.findByLabelText(/Authenticator code/);
    await user.type(totp, '123456');
    await user.click(screen.getByRole('button', { name: 'Verify and sign in' }));

    expect(await screen.findByRole('heading', { name: 'Payments', level: 1 })).toBeInTheDocument();
    expect(attempts).toBe(2);
    const login = calls.filter((c) => c.url.pathname === '/v1/auth/login');
    expect(login[1]!.body).toEqual({ email: 'ops@merchant.example', password: 'correct horse battery', totp_code: '123456' });
    // Login is a non-GET request: it must carry an idempotency key, no secrets are persisted.
    expect(window.sessionStorage.length).toBe(0);
  });
});

describe('Shell', () => {
  it('always shows the tenant switcher and env toggle; live mode shows a text label', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'GET /v1/admin/analytics/overview': { body: OVERVIEW } });
    renderApp('/');
    expect(await screen.findByLabelText('Account')).toHaveValue('ten_A');
    expect(screen.getByText('TEST MODE')).toBeInTheDocument();
    expect(screen.queryByText('LIVE MODE')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Live' }));
    expect(await screen.findByText('LIVE MODE')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Live' })).toHaveAttribute('aria-pressed', 'true');
    await waitFor(() => expect(calls.some((c) => c.headers.get('PayMesh-Environment') === 'live')).toBe(true));

    await user.selectOptions(screen.getByLabelText('Account'), 'ten_B');
    await waitFor(() => expect(calls.some((c) => c.headers.get('PayMesh-Tenant') === 'ten_B')).toBe(true));
  });
});

const OVERVIEW = {
  today: { payments: 1234, amount_succeeded: 98765400, success_rate: 0.9731 },
  by_method: [
    { method: 'upi', success_rate: 0.95, n: 900 },
    { method: 'card', success_rate: 0.9, n: 300 },
  ],
  breakers_open: [{ connection_id: 'conn_cf', method: 'upi', since: '2026-12-04T06:58:00.000Z' }],
  unknown_outcomes: 3,
  webhook_health: { pending: 2, failed_24h: 1, dlq: 0 },
  reconciliation_discrepancies: 5,
};

describe('Home', () => {
  it('renders overview metrics', async () => {
    mockFetch({ ...base, 'GET /v1/admin/analytics/overview': { body: OVERVIEW } });
    renderApp('/');
    expect(await screen.findByText('1,234')).toBeInTheDocument();
    expect(screen.getByText('97.3%')).toBeInTheDocument();
    expect(screen.getByText(/9,87,654.00|987,654.00/)).toBeInTheDocument();
    const breakers = screen.getByRole('region', { name: 'Connections with an open circuit breaker' });
    expect(within(breakers).getByText('Cashfree primary')).toBeInTheDocument();
    expect(within(breakers).getByText('Breaker open')).toBeInTheDocument();
    expect(screen.queryByText(/disabled automatically/)).not.toBeInTheDocument();
  });

  it('points to the go-live report while something blocks real payments', async () => {
    const report = (failed: number) => ({
      object: 'go_live_report', ready: failed === 0, status: failed ? 'not_ready' : 'ready_with_warnings', passed: 3, warnings: 1, failed,
      checklist_url: 'https://example.com', checked_at: '2026-12-22T10:00:00.000Z',
      items: [
        { id: 'production_mode', group: 'instance', title: 'Production mode', status: failed ? 'fail' : 'pass', message: 'm' },
        { id: 'alert_channel', group: 'operations', title: 'Alerts', status: 'warn', message: 'm' },
      ],
    });
    mockFetch({ ...base, 'GET /v1/admin/analytics/overview': { body: OVERVIEW }, 'GET /v1/admin/go_live': { body: report(1) } });
    const first = renderApp('/');
    expect(await screen.findByText(/1 item must be fixed before customers can pay for real: production mode/)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Open the go-live report' })).toHaveAttribute('href', expect.stringContaining('/go-live'));
    first.unmount();

    // Warnings alone do not nag on every visit.
    mockFetch({ ...base, 'GET /v1/admin/analytics/overview': { body: OVERVIEW }, 'GET /v1/admin/go_live': { body: report(0) } });
    renderApp('/');
    expect(await screen.findByText('1,234')).toBeInTheDocument();
    expect(screen.queryByText(/Not ready for live payments/)).not.toBeInTheDocument();
  });

  it('charts the payments created per hour, and says so quietly when the trend cannot be loaded', async () => {
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/analytics/overview': { body: OVERVIEW },
      'GET /v1/admin/analytics/timeseries': {
        body: {
          metric: 'volume',
          interval: 'hour',
          points: [
            { t: '2026-12-04T05:00:00.000Z', value: 0, n: 0 },
            { t: '2026-12-04T06:00:00.000Z', value: 7, n: 7 },
            { t: '2026-12-04T07:00:00.000Z', value: 5, n: 5 },
          ],
        },
      },
    });
    const first = renderApp('/');
    expect(await screen.findByRole('img', { name: /Payments created per hour, last 24 hours.*Total 12, highest 7/ })).toBeInTheDocument();
    expect(screen.getByText('12')).toBeInTheDocument();
    const req = calls.find((c) => c.url.pathname === '/v1/admin/analytics/timeseries')!;
    expect(req.url.searchParams.get('metric')).toBe('volume');
    expect(req.url.searchParams.get('interval')).toBe('hour');
    first.unmount();

    // Without the series the page still shows its figures; the chart gives way to a plain note.
    mockFetch({ ...base, 'GET /v1/admin/analytics/overview': { body: OVERVIEW } });
    renderApp('/');
    expect(await screen.findByText('The hourly trend is not available right now.')).toBeInTheDocument();
    expect(screen.getByText('1,234')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  it('warns when PayMesh disabled webhook endpoints automatically (07 §7.2.3)', async () => {
    mockFetch({
      ...base,
      'GET /v1/admin/analytics/overview': { body: { ...OVERVIEW, webhook_health: { ...OVERVIEW.webhook_health, disabled_endpoints: 2 } } },
    });
    renderApp('/');
    expect(await screen.findByText('2 webhook endpoints were disabled automatically.')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Review webhook endpoints' })).toHaveAttribute('href', '/webhooks');
    expect(screen.getByText('Re-enable needed')).toBeInTheDocument();
  });

  it('shows an error state with the request ID when the API fails', async () => {
    mockFetch({
      ...base,
      'GET /v1/admin/analytics/overview': {
        status: 500,
        body: { error: { type: 'api_error', code: 'internal_error', message: 'Boom', request_id: 'req_500' } },
      },
    });
    renderApp('/');
    expect(await screen.findByText('Boom')).toBeInTheDocument();
    expect(screen.getByText('req_500')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument();
  });
});

describe('Payments explorer', () => {
  it('lists payments and sends filters as API query parameters', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'GET /v1/payments': { body: { ...EMPTY_LIST, data: [PAYMENT] } } });
    renderApp('/payments');
    expect(await screen.findByRole('link', { name: PAYMENT.id })).toHaveAttribute('href', `/payments/${PAYMENT.id}`);
    const table = screen.getByRole('region', { name: 'Payments' });
    expect(within(table).getByText('₹2,500.00')).toBeInTheDocument();
    expect(within(table).getByText('Succeeded')).toBeInTheDocument();

    await user.click(screen.getByText('Filters'));
    await user.selectOptions(screen.getByLabelText('Status'), 'failed');
    await user.type(screen.getByLabelText('Amount from'), '10.50');
    await user.click(screen.getByLabelText('Only outcome uncertain'));
    await user.click(screen.getByRole('button', { name: 'Apply filters' }));

    await waitFor(() => {
      const last = calls.filter((c) => c.url.pathname === '/v1/payments').at(-1)!;
      expect(last.url.searchParams.get('status')).toBe('failed');
      expect(last.url.searchParams.get('amount[gte]')).toBe('1050');
      expect(last.url.searchParams.get('outcome_uncertain')).toBe('true');
    });
  });

  it('shows the empty state', async () => {
    mockFetch({ ...base, 'GET /v1/payments': { body: EMPTY_LIST } });
    renderApp('/payments');
    expect(await screen.findByText('No payments yet')).toBeInTheDocument();
    // It says how to make one, with an order ID that is new on every run.
    expect(screen.getByText(/curl -X POST .*\/v1\/payments/)).toHaveTextContent(`"order_id":"order_'$(date +%s)'"`);
  });
});

describe('Payment detail', () => {
  it('renders the attempt timeline with plain-language failover explanations', async () => {
    mockFetch({
      ...base,
      [`GET /v1/payments/${PAYMENT.id}`]: { body: PAYMENT },
      [`GET /v1/payments/${PAYMENT.id}/timeline`]: { body: TIMELINE },
    });
    renderApp(`/payments/${PAYMENT.id}`);
    const timeline = await screen.findByRole('list', { name: 'Attempt timeline' });
    const items = within(timeline).getAllByRole('listitem');
    expect(items).toHaveLength(5);
    expect(items[0]).toHaveTextContent('07:00:00.012');
    expect(items[0]).toHaveTextContent('Routing');
    expect(items[1]).toHaveTextContent('Attempt 1 · cashfree');
    expect(items[3]).toHaveTextContent('Failover');
    expect(items[3]).toHaveTextContent(/never fails over while money might have moved/);
    expect(items[4]).toHaveTextContent('Inquiry 1 · cashfree');
  });

  it('marks a 3-D Secure re-attempt as not a failover', async () => {
    const first = PAYMENT.attempts![0]!;
    const card: Payment = {
      ...PAYMENT,
      payment_method: { type: 'card' },
      attempts: [
        { ...first, status: 'failed', failure_code: 'authentication_required', failure_category: 'authentication_failed' },
        { ...first, id: 'att_2', sequence: 2, three_ds_requested: true, reattempt_reason: 'authentication_required' },
      ],
    };
    mockFetch({
      ...base,
      [`GET /v1/payments/${PAYMENT.id}`]: { body: card },
      [`GET /v1/payments/${PAYMENT.id}/timeline`]: { body: { payment_id: PAYMENT.id, entries: [] } },
    });
    renderApp(`/payments/${PAYMENT.id}`);
    await userEvent.setup().click(await screen.findByRole('tab', { name: 'Attempts (2)' }));
    expect(await screen.findByText('Re-attempted on the same connection with 3-D Secure (not a failover).')).toBeInTheDocument();
    expect(screen.queryByText(/Failed over because/)).not.toBeInTheDocument();
  });

  it('refund asks for confirmation stating the exact effect, then re-authenticates and retries with the same key', async () => {
    const user = userEvent.setup();
    let refundCalls = 0;
    const { calls } = mockFetch({
      ...base,
      [`GET /v1/payments/${PAYMENT.id}`]: { body: PAYMENT },
      [`GET /v1/payments/${PAYMENT.id}/timeline`]: { body: TIMELINE },
      [`POST /v1/payments/${PAYMENT.id}/refunds`]: () => {
        refundCalls++;
        if (refundCalls === 1) {
          return { status: 403, body: { error: { type: 'permission_error', code: 'reauthentication_required', message: 'Re-authenticate' } } };
        }
        return { status: 201, body: { id: 'rfd_1', object: 'refund', status: 'processing' } };
      },
      'POST /v1/auth/reauth': { body: { reauthenticated_at: '2026-12-04T07:00:00.000Z' } },
    });
    renderApp(`/payments/${PAYMENT.id}`);

    await user.click(await screen.findByRole('button', { name: 'Refund' }));
    const amount = await screen.findByLabelText(/Refund amount/);
    expect(amount).toHaveValue('2000.00'); // captured 2500 - refunded 500
    await user.clear(amount);
    await user.type(amount, '500');
    await user.click(screen.getByRole('button', { name: 'Review refund' }));

    expect(screen.getByText(/remains refundable/)).toHaveTextContent('₹1,500.00 remains refundable');
    await user.click(screen.getByRole('button', { name: 'Refund ₹500.00' }));

    // Re-auth dialog appears; enter the password.
    const pw = await screen.findByLabelText(/^Password/);
    await user.type(pw, 'hunter22');
    await user.click(screen.getByRole('button', { name: 'Confirm and continue' }));

    await waitFor(() => expect(refundCalls).toBe(2));
    const refundReqs = calls.filter((c) => c.url.pathname.endsWith('/refunds') && c.method === 'POST');
    expect(refundReqs[0]!.body).toEqual({ amount: 50000, reason: 'requested_by_customer', speed: 'normal' });
    expect(refundReqs[1]!.headers.get('Idempotency-Key')).toBe(refundReqs[0]!.headers.get('Idempotency-Key'));
    expect(refundReqs[0]!.headers.get('X-CSRF-Token')).toBe('csrf-123');
    const reauth = calls.find((c) => c.url.pathname === '/v1/auth/reauth')!;
    expect(reauth.body).toEqual({ password: 'hunter22' });
    expect(await screen.findByText(/Refund rfd_1 created/)).toBeInTheDocument();
  });

  it('keeps a refund that got no answer, so sending it again cannot make a second one', async () => {
    const user = userEvent.setup();
    let answers = false;
    const { calls } = mockFetch({
      ...base,
      [`GET /v1/payments/${PAYMENT.id}`]: () => ({ body: PAYMENT }),
      [`POST /v1/payments/${PAYMENT.id}/refunds`]: () => (answers ? { status: 201, body: { id: 'rfd_1', object: 'refund', status: 'processing' } } : { status: 504 }),
    });
    const sent = () => calls.filter((c) => c.url.pathname.endsWith('/refunds') && c.method === 'POST');
    renderApp(`/payments/${PAYMENT.id}`);
    await user.click(await screen.findByRole('button', { name: 'Refund' }));
    const amount = await screen.findByLabelText(/Refund amount/);
    await user.clear(amount);
    await user.type(amount, '100');
    await user.selectOptions(screen.getByLabelText('Reason'), 'order_cancelled');
    await user.click(screen.getByRole('button', { name: 'Review refund' }));
    await user.click(screen.getByRole('button', { name: 'Refund ₹100.00' }));
    expect(await screen.findByText(/it may have been made/)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Close dialog' }));
    answers = true;
    await user.click(screen.getByRole('button', { name: 'Refund' }));
    await user.click(await screen.findByRole('button', { name: 'Refund ₹100.00' }));
    expect(await screen.findByText(/Refund rfd_1 created/)).toBeInTheDocument();
    expect(sent()).toHaveLength(2);
    expect(sent()[1]!.body).toEqual(sent()[0]!.body);
    expect(sent()[1]!.headers.get('Idempotency-Key')).toBe(sent()[0]!.headers.get('Idempotency-Key'));
  });

  it('shows money actions only to roles that have them', async () => {
    mockFetch({
      ...base,
      'GET /v1/auth/session': { body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme India', role: 'support' }] } },
      [`GET /v1/payments/${PAYMENT.id}`]: { body: { ...PAYMENT, status: 'authorized', amount_capturable: 250000 } },
    });
    renderApp(`/payments/${PAYMENT.id}`);
    expect(await screen.findByRole('button', { name: 'Sync with provider' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Capture' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Cancel payment' })).not.toBeInTheDocument();
  });
});

describe('Analytics', () => {
  it('shows Wilson intervals, "not enough data", estimated fee labels and a chart with a data table', async () => {
    const user = userEvent.setup();
    mockFetch({
      ...base,
      'GET /v1/admin/analytics/summary': {
        body: {
          from: '2026-11-27T00:00:00.000Z',
          to: '2026-12-04T23:59:59.999Z',
          rows: [
            {
              connection_id: 'conn_cf', provider: 'cashfree', method: 'upi', attempts: 5000, succeeded: 4700, failed: 250, abandoned: 50,
              success_rate: 0.94, success_rate_ci: [0.9332, 0.9463], enough_data: true, latency_p50_ms: 820, latency_p95_ms: 2400,
              amount_succeeded: 1234500, estimated_fees: 0,
            },
            {
              connection_id: 'conn_cf', provider: 'cashfree', method: 'card', attempts: 40, succeeded: 36, failed: 4, abandoned: 0,
              success_rate: 0.9, success_rate_ci: [0.77, 0.96], enough_data: false, latency_p50_ms: 900, latency_p95_ms: 3000,
              amount_succeeded: 50000, estimated_fees: 1000,
            },
          ],
        },
      },
      'GET /v1/admin/analytics/timeseries': {
        body: { metric: 'success_rate', interval: 'day', points: [{ t: '2026-12-01T00:00:00.000Z', value: 0.93, n: 700 }, { t: '2026-12-02T00:00:00.000Z', value: 0.95, n: 720 }] },
      },
    });
    renderApp('/analytics');
    expect(await screen.findByText('94.0% (93.3–94.6%)')).toBeInTheDocument();
    expect(screen.getByText('Not enough data')).toBeInTheDocument();
    expect(screen.getByText('estimated from your configured fee schedules')).toBeInTheDocument();
    expect(screen.getAllByText(/PayMesh records/).length).toBeGreaterThan(0);

    const chart = await screen.findByRole('img', { name: /Attempt success rate/ });
    expect(chart).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Show data table' }));
    expect(screen.getByRole('columnheader', { name: 'Sample size' })).toBeInTheDocument();
    expect(screen.getByText('720')).toBeInTheDocument();
  });

  it('asks for the account’s days (Asia/Kolkata here)', async () => {
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/analytics/summary': { body: { from: '2026-11-27T00:00:00.000Z', to: '2026-12-04T23:59:59.999Z', rows: [] } },
      'GET /v1/admin/analytics/timeseries': { body: { metric: 'success_rate', interval: 'day', points: [] } },
    });
    renderApp('/analytics');
    await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/admin/analytics/summary')).toBe(true));
    const q = calls.find((c) => c.url.pathname === '/v1/admin/analytics/summary')!.url.searchParams;
    expect(q.get('created[gte]') ?? q.get('from')).toMatch(/T18:30:00\.000Z$/);
  });

  it('asks for trend metrics by the names the API serves', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/analytics/summary': { body: { from: '2026-11-27T00:00:00.000Z', to: '2026-12-04T23:59:59.999Z', rows: [] } },
      'GET /v1/admin/analytics/timeseries': { body: { metric: 'volume', interval: 'day', points: [] } },
    });
    renderApp('/analytics');
    const metric = await screen.findByLabelText('Metric');
    // internal/analytics: success_rate, volume, amount, latency_p95, unknown_rate, estimated_fees.
    const served = ['success_rate', 'volume', 'amount', 'latency_p95', 'unknown_rate', 'estimated_fees'];
    const offered = within(metric).getAllByRole('option').map((o) => (o as HTMLOptionElement).value);
    expect(offered.filter((v) => !served.includes(v))).toEqual([]);

    await user.selectOptions(metric, 'Payments (count)');
    await waitFor(() =>
      expect(calls.some((c) => c.url.pathname === '/v1/admin/analytics/timeseries' && c.url.searchParams.get('metric') === 'volume')).toBe(true),
    );
  });
});

describe('Disputes', () => {
  it('shows deadline badges at the 7/3/1 day thresholds', async () => {
    const now = Date.now();
    const mk = (id: string, days: number) => ({
      id, object: 'dispute', payment_id: 'pay_1', attempt_id: 'att_1', connection_id: 'conn_cf', provider: 'cashfree',
      provider_dispute_id: 'd', amount: 1000, currency: 'INR', reason: 'fraudulent', status: 'needs_response',
      evidence_due_by: new Date(now + days * 86_400_000 + 3_600_000).toISOString(), created_at: '2026-11-01T00:00:00.000Z', updated_at: '2026-11-01T00:00:00.000Z',
    });
    mockFetch({ ...base, 'GET /v1/disputes': { body: { ...EMPTY_LIST, data: [mk('dsp_a', 10), mk('dsp_b', 5), mk('dsp_c', 2), mk('dsp_d', 0)] } } });
    renderApp('/disputes');
    expect(await screen.findByText('Due in 10 days')).toBeInTheDocument();
    expect(screen.getByText('Due in 5 days')).toBeInTheDocument();
    expect(screen.getByText('Due in 2 days')).toBeInTheDocument();
    expect(screen.getByText('Due within 1 day')).toBeInTheDocument();
  });
});

describe('Dispute answers', () => {
  const dispute = (answer: object, extra: object = {}) => ({
    id: 'dsp_1', object: 'dispute', payment_id: 'pay_1', attempt_id: 'att_1', connection_id: 'conn_cf', provider: 'cashfree',
    provider_dispute_id: 'd1', amount: 1000, currency: 'INR', reason: 'fraudulent', status: 'needs_response',
    created_at: '2026-11-01T00:00:00.000Z', updated_at: '2026-11-01T00:00:00.000Z',
    answer: { evidence: true, accept: true, file_types: ['receipt', 'shipping'], one_file_per_type: false, file_required: true, max_text: 1000, max_file_bytes: 20971520, ...answer },
    ...extra,
  });

  it('uploads a file, asks what it shows and sends the evidence once confirmed', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/disputes/dsp_1': { body: dispute({}) },
      'POST /v1/admin/files': { status: 201, body: { id: 'file_1', object: 'file', purpose: 'dispute_evidence' } },
      'POST /v1/disputes/dsp_1/evidence': { body: dispute({}) },
    });
    const sent = () => calls.filter((c) => c.url.pathname.endsWith('/evidence'));
    renderApp('/disputes/dsp_1');
    await user.type(await screen.findByLabelText('Explanation'), 'Delivered.');
    await user.click(screen.getByRole('button', { name: 'Send to provider…' }));
    expect(await screen.findByText('Cashfree needs at least one document.')).toBeInTheDocument();

    await user.upload(screen.getByLabelText(/Add a file/), new File(['%PDF'], 'proof.pdf', { type: 'application/pdf' }));
    expect(await screen.findByText('proof.pdf')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Send to provider…' }));
    expect(await screen.findByText('Choose what each file shows.')).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText('What file 1 shows'), 'shipping');
    await user.click(screen.getByRole('button', { name: 'Send to provider…' }));
    expect(sent()).toHaveLength(0);
    await user.click(await screen.findByRole('button', { name: 'Send evidence' }));
    await waitFor(() => expect(sent()).toHaveLength(1));
    expect(sent()[0]!.body).toEqual({ evidence: { explanation: 'Delivered.' }, file_ids: ['file_1'], file_types: { file_1: 'shipping' }, submit: true });
  });

  it('takes over a file a colleague added before it saves', async () => {
    const user = userEvent.setup();
    const now: { evidence?: object } = {};
    const { calls } = mockFetch({
      ...base,
      'GET /v1/disputes/dsp_1': () => ({ body: dispute({}, now) }),
      'POST /v1/disputes/dsp_1/evidence': (r) => ({ body: dispute({}, { evidence: { ...(r.body as object), evidence: { explanation: 'Mine.' } } }) }),
    });
    const sent = () => calls.filter((c) => c.url.pathname.endsWith('/evidence'));
    renderApp('/disputes/dsp_1');
    await user.type(await screen.findByLabelText('Explanation'), 'Mine.');
    now.evidence = { file_ids: ['file_9'], file_types: { file_9: 'receipt' }, evidence: { explanation: 'Theirs.' } };
    await user.click(screen.getByRole('button', { name: 'Save draft' }));
    expect(await screen.findByText(/Their explanation, which yours replaces: “Theirs.”/)).toBeInTheDocument();
    expect(sent()).toHaveLength(0);
    await user.click(screen.getByRole('button', { name: 'Save draft' }));
    await waitFor(() => expect(sent()).toHaveLength(1));
    expect(sent()[0]!.body).toMatchObject({ evidence: { explanation: 'Mine.' }, file_ids: ['file_9'], file_types: { file_9: 'receipt' } });
  });

  it('sends nothing for a provider without an API, and says so', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/disputes/dsp_1': { body: dispute({ evidence: false, accept: false }, { provider: 'adyen' }) },
      'POST /v1/disputes/dsp_1/evidence': { body: dispute({}) },
    });
    renderApp('/disputes/dsp_1');
    expect(await screen.findByText(/PayMesh cannot send evidence to Adyen/)).toBeInTheDocument();
    expect(screen.queryByLabelText('Explanation')).toBeNull();
    await user.click(screen.getByRole('button', { name: 'I answered it there' }));
    await user.click(await screen.findByRole('button', { name: 'Yes, I answered it there' }));
    await waitFor(() => expect(calls.find((c) => c.url.pathname.endsWith('/evidence'))?.body).toEqual({ handled_externally: true }));
  });

  const ADYEN = { file_types: ['receipt', 'other'], defense_reasons: true, no_text: true, content_types: ['application/jpeg', 'application/pdf', 'image/jpeg', 'image/tiff'] };
  const REASONS = {
    ...EMPTY_LIST,
    data: [
      {
        object: 'defense_reason',
        code: 'GoodsOrServicesProvided',
        satisfied: false,
        documents: [
          { code: 'DeliveryProof', requirement: 'required' },
          { code: 'DefenseMaterial', requirement: 'one_or_more' },
          { code: 'TermsAndConditions', requirement: 'optional', available: true },
        ],
      },
      { object: 'defense_reason', code: 'WithdrawalOfTheDispute', satisfied: true, documents: [{ code: 'Withdrawal', requirement: 'one_or_more' }] },
    ],
  };

  it('asks for a defence reason and a document type for each file, and sends no text', async () => {
    const user = userEvent.setup();
    let n = 0;
    const { calls } = mockFetch({
      ...base,
      'GET /v1/disputes/dsp_1': { body: dispute(ADYEN, { provider: 'adyen', evidence: { file_ids: [], evidence: { explanation: 'Old text.' } } }) },
      'GET /v1/disputes/dsp_1/defense_reasons': { body: REASONS },
      'POST /v1/admin/files': () => ({ status: 201, body: { id: `file_${++n}`, object: 'file', purpose: 'dispute_evidence' } }),
      'POST /v1/disputes/dsp_1/evidence': { body: dispute(ADYEN, { provider: 'adyen' }) },
    });
    const sent = () => calls.filter((c) => c.url.pathname.endsWith('/evidence'));
    renderApp('/disputes/dsp_1');
    expect(await screen.findByText(/Adyen takes documents only, no text/)).toBeInTheDocument();
    expect(screen.getByText(/The text saved earlier \(Explanation\) is removed/)).toBeInTheDocument();
    expect(screen.queryByLabelText('Explanation')).toBeNull();
    const picker = screen.getByLabelText(/Add a file/);
    expect(picker).toHaveAttribute('accept', '.pdf,.jpg,.jpeg');
    expect(screen.getByText(/Adyen takes PDF or JPEG files only, at most 4 MB each/)).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Send to provider…' }));
    expect(await screen.findByText('Choose a defence reason.')).toBeInTheDocument();
    await user.selectOptions(await screen.findByLabelText(/^Defence reason/), 'GoodsOrServicesProvided');
    const docs = screen.getByRole('list', { name: 'Documents for this reason' });
    expect(within(docs).getByText('Delivery proof')).toBeInTheDocument();
    expect(within(docs).getByText('Required, one file')).toBeInTheDocument();
    expect(within(docs).getByText('Required, one or more files')).toBeInTheDocument();
    expect(within(docs).getByText('Adyen already has one')).toBeInTheDocument();

    await user.upload(picker, new File(['%PDF'], 'proof.pdf', { type: 'application/pdf' }));
    expect(await screen.findByText('proof.pdf')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Send to provider…' }));
    expect(await screen.findByText('Choose the document type of each file.')).toBeInTheDocument();
    await user.selectOptions(screen.getByLabelText('Document type of file 1'), 'DeliveryProof');
    await user.click(screen.getByRole('button', { name: 'Send to provider…' }));
    expect(await screen.findByText('Adyen needs a file of type “Defense material” for this defence reason.')).toBeInTheDocument();

    await user.upload(picker, new File(['%PDF'], 'letter.pdf', { type: 'application/pdf' }));
    expect(await screen.findByText('letter.pdf')).toBeInTheDocument();
    await user.selectOptions(screen.getByLabelText('Document type of file 2'), 'DeliveryProof');
    await user.click(screen.getByRole('button', { name: 'Send to provider…' }));
    expect(await screen.findByText('Adyen takes one file of type “Delivery proof”.')).toBeInTheDocument();
    await user.selectOptions(screen.getByLabelText('Document type of file 2'), 'DefenseMaterial');
    await user.click(screen.getByRole('button', { name: 'Send to provider…' }));
    expect(sent()).toHaveLength(0);
    expect(await screen.findByText(/PayMesh sends the defence reason “Goods or services provided” and 2 files to Adyen/)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Send evidence' }));
    await waitFor(() => expect(sent()).toHaveLength(1));
    expect(sent()[0]!.body).toEqual({
      evidence: { explanation: null },
      file_ids: ['file_1', 'file_2'],
      defense_reason: 'GoodsOrServicesProvided',
      document_types: { file_1: 'DeliveryProof', file_2: 'DefenseMaterial' },
      submit: true,
    });
  });

  it('refuses a file type the provider does not take, and sends a satisfied reason without files', async () => {
    const user = userEvent.setup({ applyAccept: false });
    const { calls } = mockFetch({
      ...base,
      'GET /v1/disputes/dsp_1': { body: dispute(ADYEN, { provider: 'adyen' }) },
      'GET /v1/disputes/dsp_1/defense_reasons': { body: REASONS },
      'POST /v1/disputes/dsp_1/evidence': { status: 400, body: { error: { type: 'invalid_request_error', code: 'parameter_invalid', message: 'Adyen refused the defence.', param: 'defense_reason' } } },
    });
    renderApp('/disputes/dsp_1');
    await user.upload(await screen.findByLabelText(/Add a file/), new File(['png'], 'shot.png', { type: 'image/png' }));
    expect(await screen.findByText('Adyen takes PDF or JPEG files only.')).toBeInTheDocument();
    expect(calls.some((c) => c.url.pathname === '/v1/admin/files')).toBe(false);

    await user.selectOptions(await screen.findByLabelText(/^Defence reason/), 'WithdrawalOfTheDispute');
    expect(screen.getByText(/Adyen already has what this reason needs/)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Save draft' }));
    expect(await screen.findByText(/Adyen refused the defence/)).toBeInTheDocument();
    expect(calls.find((c) => c.url.pathname.endsWith('/evidence'))!.body).toEqual({ file_ids: [], defense_reason: 'WithdrawalOfTheDispute', document_types: {}, submit: false });
  });

  it('shows the server error when the defence reasons cannot be loaded', async () => {
    mockFetch({
      ...base,
      'GET /v1/disputes/dsp_1': { body: dispute(ADYEN, { provider: 'adyen' }) },
      'GET /v1/disputes/dsp_1/defense_reasons': { status: 422, body: { error: { type: 'invalid_request_error', code: 'capability_not_supported', message: 'This connection has no defence reasons.' } } },
    });
    renderApp('/disputes/dsp_1');
    expect(await screen.findByText(/This connection has no defence reasons/)).toBeInTheDocument();
    expect(screen.queryByLabelText(/^Defence reason/)).toBeNull();
  });

  it('offers no second answer while the provider has not confirmed the first', async () => {
    mockFetch({
      ...base,
      'GET /v1/disputes/dsp_1': {
        body: dispute({}, { evidence_submitted_at: '2026-11-02T00:00:00.000Z', evidence: { file_ids: [], evidence: { explanation: 'Sent.' }, submission_pending_since: '2026-11-02T00:00:00.000Z' } }),
      },
    });
    renderApp('/disputes/dsp_1');
    expect(await screen.findByText(/has not confirmed your answer yet/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Accept dispute' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Send to provider…' })).toBeNull();
  });
});

describe('Webhooks', () => {
  it('creating an endpoint shows the whsec_ secret exactly once', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/webhook_endpoints': { body: EMPTY_LIST },
      'POST /v1/admin/webhook_endpoints': {
        status: 201,
        body: { id: 'we_1', object: 'webhook_endpoint', url: 'https://m.example/hooks', events: ['payment.*'], api_version: '2026-12-01', status: 'active', secret: 'whsec_supersecret', created_at: '2026-12-04T00:00:00.000Z' },
      },
    });
    renderApp('/webhooks');
    await user.click(await screen.findByRole('button', { name: 'Add endpoint' }));
    await user.type(screen.getByLabelText(/Endpoint URL/), 'https://m.example/hooks');
    await user.click(screen.getByRole('button', { name: 'Create endpoint' }));
    expect(await screen.findByTestId('secret-value')).toHaveTextContent('whsec_supersecret');
    const post = calls.find((c) => c.method === 'POST' && c.url.pathname === '/v1/admin/webhook_endpoints')!;
    expect(post.body).toEqual({ url: 'https://m.example/hooks', events: ['payment.*', 'refund.*'] });
    // "Done" is only enabled after acknowledging.
    const done = screen.getByRole('button', { name: 'Done' });
    expect(done).toBeDisabled();
    fireEvent.click(screen.getByLabelText('I have stored this secret somewhere safe'));
    expect(done).toBeEnabled();
  });
});

describe('Alerts', () => {
  const ALERT = {
    id: 'alr_1', object: 'alert', kind: 'breaker_open', severity: 'critical', status: 'open', summary: 'Razorpay is not answering for upi',
    details: {}, url: 'http://localhost:8080/dashboard/providers/conn_1', opened_at: '2026-12-04T00:00:00.000Z', ended_at: null,
  };
  const CHANNEL = {
    id: 'alc_1', object: 'alert_channel', type: 'slack', name: 'On-call', target: 'hooks.slack.com', alerts: ['breaker_open'], status: 'active',
    last_sent_at: null, last_error: null, last_error_at: null, created_at: '2026-12-04T00:00:00.000Z',
  };

  it('lists open alerts, adds a signed webhook channel and reports a refused test', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/alerts': { body: { ...EMPTY_LIST, data: [ALERT] } },
      'GET /v1/admin/alert_channels': { body: { ...EMPTY_LIST, data: [CHANNEL] } },
      'POST /v1/admin/alert_channels': { status: 201, body: { ...CHANNEL, id: 'alc_2', type: 'webhook', secret: 'whsec_alerts' } },
      'POST /v1/admin/alert_channels/alc_1/test': { body: { object: 'alert_channel_test', sent: false, error: 'HTTP 404' } },
    });
    renderApp('/alerts');
    expect(await screen.findByRole('link', { name: /Razorpay is not answering/ })).toHaveAttribute('href', '/providers/conn_1');
    await user.click(await screen.findByRole('button', { name: 'Send a test to On-call' }));
    expect(await screen.findByText('The test message was not accepted.')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Add channel' }));
    await user.selectOptions(screen.getByLabelText('Send to'), 'webhook');
    await user.type(screen.getByLabelText(/^Name/), 'Pager');
    await user.type(screen.getByLabelText(/^URL/), 'https://m.example/alerts');
    await user.click(screen.getByLabelText('Every alert'));
    expect(screen.getByRole('button', { name: 'Save channel' })).toBeDisabled();
    await user.click(screen.getByLabelText('Capture failed'));
    await user.click(screen.getByRole('button', { name: 'Save channel' }));
    expect(await screen.findByTestId('secret-value')).toHaveTextContent('whsec_alerts');
    expect(calls.find((c) => c.method === 'POST' && c.url.pathname === '/v1/admin/alert_channels')!.body).toEqual({
      type: 'webhook', name: 'Pager', alerts: ['capture_failed'], url: 'https://m.example/alerts',
    });
  });
});

describe('Payment links', () => {
  const LINK = {
    id: 'plink_1', object: 'payment_link', url: 'https://pay.example/l/abc', amount: 49900, currency: 'INR', description: 'Invoice 7', status: 'active',
    max_uses: 1, use_count: 0, emailed_at: null, qr_code: '<svg xmlns="http://www.w3.org/2000/svg"/>', expires_at: null, created_at: '2026-12-04T00:00:00.000Z',
  };

  it('creates a link in minor units and shows it with its QR code and payments', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/payment_links': { body: EMPTY_LIST },
      'POST /v1/payment_links': { status: 201, body: LINK },
      'GET /v1/payment_links/plink_1': { body: LINK },
      'GET /v1/payments': { body: { ...EMPTY_LIST, data: [PAYMENT] } },
    });
    renderApp('/payment-links');
    await user.click(await screen.findByRole('button', { name: 'Create link' }));
    await user.type(screen.getByLabelText(/^Amount/), '499');
    await user.type(screen.getByLabelText(/^Description/), 'Invoice 7');
    await user.type(screen.getByLabelText(/^Number of payments/), '1');
    await user.click(screen.getByRole('button', { name: 'Create payment link' }));
    expect(await screen.findByRole('img', { name: /QR code/ })).toHaveAttribute('src', expect.stringMatching(/^data:image\/svg\+xml,/));
    expect(await screen.findByRole('link', { name: PAYMENT.id })).toBeInTheDocument();
    expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ amount: 49900, currency: 'INR', description: 'Invoice 7', max_uses: 1 });
    expect(calls.find((c) => c.url.pathname === '/v1/payments')!.url.searchParams.get('payment_link_id')).toBe('plink_1');
    // Test links are not e-mailed.
    expect(screen.queryByRole('button', { name: /by e-mail/ })).not.toBeInTheDocument();
  });
});

describe('Webhook endpoint disabled by PayMesh', () => {
  it('explains why and re-enables it through resume', async () => {
    const user = userEvent.setup();
    const endpoint = {
      id: 'we_dis',
      object: 'webhook_endpoint',
      url: 'https://m.example/hooks',
      events: ['payment.*'],
      api_version: '2026-12-01',
      status: 'disabled',
      disabled_reason: 'no successful delivery for 3 days',
      failing_since: '2026-12-01T09:00:00.000Z',
      created_at: '2026-11-20T00:00:00.000Z',
    };
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/webhook_endpoints/we_dis': { body: endpoint },
      'GET /v1/admin/webhook_endpoints/we_dis/deliveries': { body: EMPTY_LIST },
      'POST /v1/admin/webhook_endpoints/we_dis/resume': { body: { ...endpoint, status: 'active', disabled_reason: undefined, failing_since: undefined } },
    });
    renderApp('/webhooks/we_dis');
    expect(await screen.findByText('PayMesh disabled this endpoint automatically')).toBeInTheDocument();
    expect(screen.getByText(/no successful delivery for 3 days/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Pause' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Re-enable' }));
    expect(screen.getByText(/not resent automatically/)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Re-enable deliveries' }));
    await waitFor(() =>
      expect(calls.some((c) => c.method === 'POST' && c.url.pathname === '/v1/admin/webhook_endpoints/we_dis/resume')).toBe(true),
    );
    expect(calls.some((c) => c.url.pathname.endsWith('/pause'))).toBe(false);
  });
});

describe('Users & roles', () => {
  it('shows a missing support refund limit and sets one in minor units', async () => {
    const user = userEvent.setup();
    const support = {
      id: 'usr_sup',
      object: 'user',
      email: 'help@merchant.example',
      role: 'support',
      mfa_enabled: true,
      status: 'active',
      created_at: '2026-11-01T00:00:00.000Z',
      refund_limit: null,
    };
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/users': { body: { ...EMPTY_LIST, data: [support] } },
      'PATCH /v1/admin/users/usr_sup': { body: { ...support, refund_limit: 500000 } },
    });
    renderApp('/settings/users');
    expect(await screen.findByText('Not set (cannot refund)')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Set limit for help@merchant.example' }));
    const input = await screen.findByLabelText(/^Limit \(INR\)/);
    await user.type(input, '5,000x');
    await user.click(screen.getByRole('button', { name: 'Save limit' }));
    expect(await screen.findByText(/Enter an amount in INR/)).toBeInTheDocument();
    await user.clear(input);
    await user.type(input, '5000');
    await user.click(screen.getByRole('button', { name: 'Save limit' }));
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true));
    const patch = calls.find((c) => c.method === 'PATCH')!;
    expect(patch.url.pathname).toBe('/v1/admin/users/usr_sup');
    expect(patch.body).toEqual({ refund_limit: 500000 });
    expect(await screen.findByText('Refund limit saved.')).toBeInTheDocument();
  });
});

describe('Money outcomes', () => {
  it('warns about a capture taken back and refunds a duplicate charge', async () => {
    const user = userEvent.setup();
    const payment: Payment = {
      ...PAYMENT,
      amount_refunded: 250000,
      capture_failed: true,
      duplicate_detected: true,
      attempts: [{ ...PAYMENT.attempts![0]!, duplicate_provider_payment_ids: ['pay_dup'] }],
      refunds: [],
    };
    const { calls } = mockFetch({
      ...base,
      [`GET /v1/payments/${PAYMENT.id}`]: { body: payment },
      [`POST /v1/payments/${PAYMENT.id}/refunds`]: { status: 201, body: { id: 'rfd_1', object: 'refund', status: 'processing' } },
    });
    renderApp(`/payments/${PAYMENT.id}`);
    expect(await screen.findByText(/did not go through/)).toBeInTheDocument();
    expect(screen.getByText(/charged twice/)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Refund' }));
    const dialog = await screen.findByRole('dialog');
    await user.selectOptions(within(dialog).getByLabelText(/Charge to refund/), 'pay_dup');
    await user.click(within(dialog).getByRole('button', { name: 'Review refund' }));
    expect(within(dialog).getByText(/duplicate charge pay_dup/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: /^Refund/ }));
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.url.pathname.endsWith('/refunds'))).toBe(true));
    expect(calls.find((c) => c.method === 'POST' && c.url.pathname.endsWith('/refunds'))!.body).toEqual({
      amount: 250000,
      reason: 'duplicate',
      speed: 'normal',
      provider_payment_id: 'pay_dup',
    });
  });
});

describe('Routing policy activation', () => {
  it('warns that parallel attempts while unknown may charge customers twice', async () => {
    const user = userEvent.setup();
    const draft = {
      name: 'Parallel',
      defaults: { failover: { allow_parallel_on_unknown: true } },
      rules: [],
      fallback: { type: 'priority', connections: ['conn_cf'] },
    };
    mockFetch({
      ...base,
      'GET /v1/admin/routing_policies/rp_1': {
        body: { id: 'rp_1', object: 'routing_policy', name: 'Parallel', active_version: 1, draft, versions: [], created_at: '2026-11-01T00:00:00.000Z' },
      },
    });
    renderApp('/routing/rp_1');
    await user.click(await screen.findByRole('button', { name: 'Activate' }));
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText(/Customers may be charged twice and refunded/)).toBeInTheDocument();
    // The session's role in ten_A is owner: the owner sees that the change is audited.
    expect(within(dialog).getByText(/recorded in the audit log/)).toBeInTheDocument();
  });

  it('activates the draft on the screen and says which version it is', async () => {
    const user = userEvent.setup();
    const draft = { name: 'P', rules: [], fallback: { type: 'priority', connections: ['conn_cf'] } };
    const body = () => ({ body: { id: 'rp_1', object: 'routing_policy', name: 'P', active_version: 1, draft, draft_version: 7, versions: [], created_at: '2026-11-01T00:00:00.000Z' } });
    const { calls } = mockFetch({ ...base, 'GET /v1/admin/routing_policies/rp_1': body, 'POST /v1/admin/routing_policies/rp_1/activate': body });
    const sent = () => calls.filter((c) => c.method === 'POST');
    renderApp('/routing/rp_1');
    await user.click(await screen.findByRole('button', { name: 'Activate' }));
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Activate' }));
    await waitFor(() => expect(sent()[0]?.body).toEqual({ document: draft, draft_version: 7 }));
  });
});

describe('Reconciliation run', () => {
  it('shows its items and UTC days once it is done', async () => {
    let status = 'queued';
    const items = () => ({ body: { ...EMPTY_LIST, data: status === 'queued' ? [] : [{ id: 'rci_1', outcome: 'missing_at_provider', details: {} }] } });
    mockFetch({
      ...base,
      'GET /v1/admin/reconciliation/runs/rcn_1': () => {
        const body = { id: 'rcn_1', connection_id: 'conn_cf', source: 'provider_api', status, period_start: '2026-12-05T00:00:00.000Z', period_end: '2026-12-05T00:00:00.000Z' };
        status = 'completed';
        return { body };
      },
      'GET /v1/admin/reconciliation/runs/rcn_1/items': items,
    });
    renderApp('/reconciliation/rcn_1');
    expect(await screen.findByText('rci_1', {}, { timeout: 7000 })).toBeInTheDocument();
    expect(screen.getByText(/Dec 0?5, 2026|0?5 Dec 2026/)).not.toHaveTextContent('–');
  }, 10_000);
});

describe('Reconciliation run origin', () => {
  const run = (id: string, origin: string) => ({
    id, object: 'reconciliation_run', connection_id: 'conn_cf', source: 'file', status: 'completed', origin,
    period_start: '2026-12-05T00:00:00.000Z', period_end: '2026-12-05T00:00:00.000Z', created_at: '2026-12-06T00:00:00.000Z',
  });

  it('labels runs started from a provider report', async () => {
    mockFetch({ ...base, 'GET /v1/admin/reconciliation/runs': { body: { ...EMPTY_LIST, data: [run('rcn_1', 'provider_report'), run('rcn_2', 'scheduled'), run('rcn_3', 'manual')] } } });
    renderApp('/reconciliation');
    expect(await screen.findByText('Provider report')).toBeInTheDocument();
    expect(screen.getByText('Daily schedule')).toBeInTheDocument();
    expect(screen.getByText('Manual')).toBeInTheDocument();
    expect(screen.queryByText('provider_report')).toBeNull();
  });

  it('says on the run that the provider announced the report', async () => {
    mockFetch({ ...base, 'GET /v1/admin/reconciliation/runs/rcn_1': { body: run('rcn_1', 'provider_report') }, 'GET /v1/admin/reconciliation/runs/rcn_1/items': { body: EMPTY_LIST } });
    renderApp('/reconciliation/rcn_1');
    expect(await screen.findByText(/Provider report \(announced by the provider, imported by PayMesh\)/)).toBeInTheDocument();
  });
});

describe('A lost answer', () => {
  it('says that the secret of a new key cannot be shown', async () => {
    const user = userEvent.setup();
    mockFetch({ ...base, 'GET /v1/admin/api_keys': { body: EMPTY_LIST }, 'POST /v1/admin/api_keys': { status: 201, body: { id: 'key_1', name: 'Shop' } } });
    renderApp('/developers/api-keys');
    await user.click(await screen.findByRole('button', { name: 'Create API key' }));
    await user.type(await screen.findByLabelText(/^Name/), 'Shop');
    await user.click(screen.getByRole('button', { name: 'Create key' }));
    expect(await screen.findByText(/secret of “Shop” arrived/)).toBeInTheDocument();
  });

  it('shows the error of a dialog inside the dialog', async () => {
    const user = userEvent.setup();
    mockFetch({ ...base, 'GET /v1/payment_links': { body: EMPTY_LIST }, 'POST /v1/payment_links': { status: 400, body: { error: { code: 'amount_invalid', message: 'amount is too small' } } } });
    renderApp('/payment-links');
    await user.click(await screen.findByRole('button', { name: 'Create link' }));
    const dialog = await screen.findByRole('dialog');
    await user.type(within(dialog).getByLabelText(/^Amount/), '12,50');
    expect(within(dialog).getByText('Enter an amount in INR, such as 12.50')).toBeInTheDocument();
    await user.clear(within(dialog).getByLabelText(/^Amount/));
    await user.type(within(dialog).getByLabelText(/^Amount/), '1');
    await user.click(within(dialog).getByRole('button', { name: 'Create payment link' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('amount is too small');
  });
});

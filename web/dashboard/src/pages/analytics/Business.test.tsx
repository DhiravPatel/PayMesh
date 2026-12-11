import { describe, expect, it } from 'vitest';
import { act, configure, fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { MockRequest } from '../../test/utils';
import { autoInterval, presetDays, rangeError, spanDays } from './range';

// The page loads lazily and asks for seven things at once: give a busy test run time.
configure({ asyncUtilTimeout: 5000 });

const kpis = (over: Record<string, number> = {}) => ({
  payments: 0, succeeded: 0, failed: 0, success_rate: 0, gross_volume: 0, average_order_value: 0, refunds: 0, refunded_amount: 0, refund_rate: 0,
  disputes: 0, disputed_amount: 0, disputes_lost_amount: 0, dispute_rate: 0, net_volume: 0, fees_reported: 0, estimated_fees: 0, customers: 0, ...over,
});

const LABEL = 'PayMesh records, not bank settlement, until reconciled. Estimated fees come from your configured fee schedules.';

const REVENUE = {
  object: 'analytics_revenue',
  currency: 'INR',
  timezone: 'Asia/Kolkata',
  interval: 'day',
  from: '2026-11-11T18:30:00.000Z',
  to: '2026-12-11T18:30:00.000Z',
  current: kpis({
    payments: 120, succeeded: 100, failed: 20, success_rate: 0.8333, gross_volume: 5000000, average_order_value: 50000, refunds: 2, refunded_amount: 100000,
    refund_rate: 0.02, disputes: 1, dispute_rate: 0.01, net_volume: 4900000, customers: 40,
  }),
  previous: kpis({ payments: 100, succeeded: 80, gross_volume: 4464286, success_rate: 0.85, customers: 0 }),
  // Gross up 12%, net with nothing to compare, success rate 1.7 points lower, refund rate 0.5 points higher.
  change: { gross_volume: 0.12, net_volume: null, succeeded: 0.25, average_order_value: -0.104, customers: null, success_rate: -0.0167, refund_rate: 0.005, dispute_rate: 0 },
  periods: [
    { start: '2026-12-09T18:30:00.000Z', end: '2026-12-10T18:30:00.000Z', payments: 60, succeeded: 50, success_rate: 0.83, gross_volume: 2500000, refunded_amount: 100000, disputes_lost_amount: 0, net_volume: 2400000, average_order_value: 50000 },
    { start: '2026-12-10T18:30:00.000Z', end: '2026-12-11T18:30:00.000Z', payments: 60, succeeded: 50, success_rate: 0.83, gross_volume: 2500000, refunded_amount: 0, disputes_lost_amount: 0, net_volume: 2500000, average_order_value: 50000 },
  ],
  label: LABEL,
};

const row = (key: string, over: Record<string, unknown> = {}) => ({
  key, payments: 0, succeeded: 0, failed: 0, success_rate: 0, gross_volume: 0, failed_amount: 0, average_order_value: 0, payment_share: 0, volume_share: 0, ...over,
});

const breakdownBody = (dimension: string, rows: unknown[], other?: unknown) => ({
  object: 'analytics_breakdown', dimension, currency: 'INR', timezone: 'Asia/Kolkata', from: REVENUE.from, to: REVENUE.to, rows, ...(other ? { other } : {}), label: LABEL,
});

function breakdown(req: MockRequest) {
  const d = req.url.searchParams.get('dimension');
  if (d === 'weekday_hour') {
    const rows = [];
    for (let day = 1; day <= 7; day++) {
      for (let h = 0; h < 24; h++) {
        const n = day === 1 && h === 9 ? 12 : day === 5 && h === 20 ? 30 : 0;
        rows.push(row(`${day}-${h}`, n ? { payments: n, succeeded: n - 1, success_rate: (n - 1) / n, gross_volume: n * 10000 } : {}));
      }
    }
    return { body: breakdownBody('weekday_hour', rows) };
  }
  if (d === 'failure_code') {
    return {
      body: breakdownBody('failure_code', [
        row('insufficient_funds', { payments: 12, failed: 12, failed_amount: 600000, payment_share: 0.6 }),
        row('', { payments: 8, failed: 8, failed_amount: 400000, payment_share: 0.4 }),
      ]),
    };
  }
  if (d === 'card_network') return { body: breakdownBody('card_network', []) };
  return {
    body: breakdownBody(
      'method',
      [
        row('upi', { payments: 80, succeeded: 70, failed: 10, success_rate: 0.875, gross_volume: 3500000, average_order_value: 50000, failed_amount: 500000, payment_share: 0.667, volume_share: 0.7 }),
        row('card', { payments: 30, succeeded: 25, failed: 5, success_rate: 0.8333, gross_volume: 1250000, average_order_value: 50000, payment_share: 0.25, volume_share: 0.25 }),
      ],
      row('other', { payments: 10, succeeded: 5, failed: 5, success_rate: 0.5, gross_volume: 250000, average_order_value: 50000, payment_share: 0.083, volume_share: 0.05 }),
    ),
  };
}

const CUSTOMERS = {
  object: 'analytics_customers', currency: 'INR', timezone: 'Asia/Kolkata', from: REVENUE.from, to: REVENUE.to,
  paying_customers: 40, new_customers: 25, returning_customers: 15, repeat_customers: 10, repeat_rate: 0.25, customers_created: 30,
  revenue_per_customer: 112500, payments_per_customer: 2.25, average_lifetime_value: 300000, guest_payments: 10, guest_volume: 500000, customer_volume: 4500000,
  top_customers: [
    { customer_id: 'cus_TOP1', reference: 'acct-42', payments: 6, gross_volume: 900000, lifetime_value: 2400000, first_paid_at: '2026-01-05T10:00:00.000Z', last_paid_at: '2026-12-10T10:00:00.000Z' },
    { customer_id: 'cus_TOP2', payments: 3, gross_volume: 450000, lifetime_value: 450000, first_paid_at: '2026-12-01T10:00:00.000Z', last_paid_at: '2026-12-09T10:00:00.000Z' },
  ],
  label: LABEL,
};

const FUNNEL = {
  object: 'analytics_funnel', from: REVENUE.from, to: REVENUE.to,
  checkout: [{ step: 'created', count: 200, rate: 1 }, { step: 'payment_started', count: 150, rate: 0.75 }, { step: 'completed', count: 120, rate: 0.6 }],
  checkout_closed: 50,
  payments: [{ step: 'created', count: 130, rate: 1 }, { step: 'reached_provider', count: 125, rate: 0.9615 }, { step: 'succeeded', count: 100, rate: 0.7692 }],
  failed: 20, abandoned: 3, pending: 2, recovered_by_retry: 7,
  payment_links: [{ step: 'created', count: 0, rate: 0 }, { step: 'paid', count: 0, rate: 0 }, { step: 'completed', count: 0, rate: 0 }],
  label: LABEL,
};

const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/admin/analytics/summary': { body: { from: REVENUE.from, to: REVENUE.to, rows: [] } },
  'GET /v1/admin/analytics/timeseries': { body: { metric: 'success_rate', interval: 'day', points: [] } },
  'GET /v1/admin/analytics/revenue': { body: REVENUE },
  'GET /v1/admin/analytics/breakdown': breakdown,
  'GET /v1/admin/analytics/customers': { body: CUSTOMERS },
  'GET /v1/admin/analytics/funnel': { body: FUNNEL },
};

const last = (calls: MockRequest[], path: string) => calls.filter((c) => c.url.pathname === path).at(-1)?.url.searchParams;

describe('analytics ranges', () => {
  it('chooses days, weeks or months by the length of the range', () => {
    expect(autoInterval(7)).toBe('day');
    expect(autoInterval(31)).toBe('day');
    expect(autoInterval(32)).toBe('week');
    expect(autoInterval(120)).toBe('week');
    expect(autoInterval(121)).toBe('month');
    expect(presetDays('7d', '2026-12-11')).toEqual({ from: '2026-12-05', to: '2026-12-11' });
    expect(spanDays(...Object.values(presetDays('12m', '2026-12-11')) as [string, string])).toBe(365);
    expect(rangeError('2026-12-11', '2026-12-01')).toMatch(/before/);
    expect(rangeError('2025-01-01', '2026-12-01')).toMatch(/366 days/);
    expect(rangeError('2026-01-01', '2026-12-31')).toBeNull();
  });
});

describe('Business analytics', () => {
  it('shows the key figures with their change against the previous period', async () => {
    const { calls } = mockFetch(base);
    renderApp('/analytics');
    const tiles = await screen.findByRole('list', { name: 'Key figures in INR' });
    const tile = (label: string) => within(tiles).getByText(label).closest('.metric')!;
    expect(tile('Gross volume')).toHaveTextContent('₹50,000.00');
    expect(tile('Gross volume')).toHaveTextContent('Up 12.0% vs the previous 30 days');
    // Nothing to compare with: a dash.
    expect(tile('Net volume')).toHaveTextContent('₹49,000.00');
    expect(tile('Net volume')).toHaveTextContent('—');
    expect(tile('Net volume')).toHaveTextContent('No comparison');
    expect(tile('Succeeded payments')).toHaveTextContent('100');
    // Rates change in percentage points.
    expect(tile('Success rate')).toHaveTextContent('83.3%');
    expect(tile('Success rate')).toHaveTextContent('Down 1.7 pp');
    expect(tile('Average order value')).toHaveTextContent('Down 10.4%');
    expect(tile('Refund rate')).toHaveTextContent('2.00%');
    expect(tile('Refund rate')).toHaveTextContent('Up 0.50 pp');
    expect(tile('Dispute rate')).toHaveTextContent('No change 0.00 pp');
    expect(tile('Paying customers')).toHaveTextContent('40');
    expect(screen.getAllByText(LABEL).length).toBeGreaterThan(0);

    // The last 30 days of the account (Asia/Kolkata), by day, in the account's currency.
    const q = last(calls, '/v1/admin/analytics/revenue')!;
    expect(q.get('from')).toMatch(/T18:30:00\.000Z$/);
    expect(q.get('to')).toMatch(/T18:30:00\.000Z$/);
    expect((Date.parse(q.get('to')!) - Date.parse(q.get('from')!)) / 86_400_000).toBe(30);
    expect(q.get('interval')).toBe('day');
    expect(q.has('currency')).toBe(false);
    // The provider comparison follows the same range.
    expect(last(calls, '/v1/admin/analytics/summary')!.get('from')).toBe(q.get('from'));
  });

  it('draws revenue per period with a table to read instead', async () => {
    const user = userEvent.setup();
    mockFetch(base);
    renderApp('/analytics');
    const chart = await screen.findByRole('img', { name: /Gross volume, net volume and refunds per day \(INR\)/ });
    expect(chart).toBeInTheDocument();
    const section = chart.closest('section')!;
    expect(within(section).getByRole('list', { name: 'Legend' })).toHaveTextContent('Gross volumeNet volumeRefunds');
    await user.click(within(section).getByRole('button', { name: 'Show revenue by period' }));
    const table = within(section).getByRole('table');
    expect(within(table).getAllByRole('columnheader').map((c) => c.textContent)).toEqual(['Period', 'Gross volume', 'Net volume', 'Refunds']);
    expect(within(table).getAllByRole('row')[1]).toHaveTextContent('₹25,000.00₹24,000.00₹1,000.00');
  });

  it('changes the range, the period length and the currency of every section', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(base);
    renderApp('/analytics');
    await screen.findByRole('list', { name: 'Key figures in INR' });

    await user.click(screen.getByRole('button', { name: '12 months' }));
    await waitFor(() => expect(last(calls, '/v1/admin/analytics/revenue')!.get('interval')).toBe('month'));
    const year = last(calls, '/v1/admin/analytics/revenue')!;
    expect((Date.parse(year.get('to')!) - Date.parse(year.get('from')!)) / 86_400_000).toBe(365);
    expect(screen.getByRole('button', { name: '12 months' })).toHaveAttribute('aria-pressed', 'true');

    await user.click(screen.getByRole('button', { name: '90 days' }));
    await waitFor(() => expect(last(calls, '/v1/admin/analytics/revenue')!.get('interval')).toBe('week'));

    // An override wins over the automatic choice.
    await user.selectOptions(screen.getByLabelText('Period length'), 'Daily');
    await waitFor(() => expect(last(calls, '/v1/admin/analytics/revenue')!.get('interval')).toBe('day'));

    await user.selectOptions(screen.getByLabelText('Currency'), 'USD');
    await waitFor(() => expect(last(calls, '/v1/admin/analytics/revenue')!.get('currency')).toBe('USD'));
    await waitFor(() => expect(last(calls, '/v1/admin/analytics/customers')!.get('currency')).toBe('USD'));
    await waitFor(() => expect(last(calls, '/v1/admin/analytics/breakdown')!.get('currency')).toBe('USD'));
    // Funnels count every currency.
    expect(last(calls, '/v1/admin/analytics/funnel')!.has('currency')).toBe(false);
  });

  it('takes a custom range and refuses one longer than the API serves', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(base);
    renderApp('/analytics');
    await screen.findByRole('list', { name: 'Key figures in INR' });
    await user.click(screen.getByRole('button', { name: 'Custom' }));
    const from = screen.getByLabelText('From');
    const to = screen.getByLabelText('To');
    fireEvent.change(to, { target: { value: '2026-11-30' } });
    fireEvent.change(from, { target: { value: '2026-11-01' } });
    await waitFor(() => {
      const q = last(calls, '/v1/admin/analytics/revenue')!;
      expect((Date.parse(q.get('to')!) - Date.parse(q.get('from')!)) / 86_400_000).toBe(30);
      expect(q.get('from')).toBe('2026-10-31T18:30:00.000Z');
    });

    fireEvent.change(from, { target: { value: '2025-01-01' } });
    expect(await screen.findByText('Choose a range to see analytics')).toBeInTheDocument();
    expect(from).toHaveAccessibleDescription(/Choose at most 366 days/);
    expect(screen.queryByRole('list', { name: 'Key figures in INR' })).not.toBeInTheDocument();
  });

  it('breaks payments down by a dimension, with an Other row and top failure reasons', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(base);
    renderApp('/analytics');
    const table = await screen.findByRole('table', { name: /Payments by payment method/ });
    expect(within(table).getAllByRole('columnheader').map((c) => c.textContent)).toEqual([
      'Method', 'Payments', 'Success rate', 'Gross volume', 'Volume share', 'Average order', 'Failed amount',
    ]);
    const rows = within(table).getAllByRole('row');
    expect(rows[1]).toHaveTextContent('UPI');
    expect(rows[1]).toHaveTextContent('87.5%');
    expect(rows[1]).toHaveTextContent('₹35,000.00');
    expect(rows[1]).toHaveTextContent('70.0%');
    expect(rows[3]).toHaveTextContent('Other');
    expect(rows[3]).toHaveTextContent('50.0%');

    const select = screen.getByLabelText('Split payments by');
    const offered = within(select).getAllByRole('option').map((o) => o.textContent);
    expect(offered).toContain('Card issuing country');
    expect(offered).toContain('Failure reason (code)');

    await user.selectOptions(select, 'Failure reason (code)');
    expect(await screen.findByRole('heading', { name: 'Top failure reasons' })).toBeInTheDocument();
    const failures = await screen.findByRole('table', { name: /Failed payments by failure reason \(code\)/ });
    expect(within(failures).getAllByRole('columnheader').map((c) => c.textContent)).toEqual(['Reason', 'Failed payments', 'Share of failures', 'Failed amount']);
    expect(within(failures).getAllByRole('row')[1]).toHaveTextContent('Insufficient fundsinsufficient_funds1260.0%₹6,000.00');
    expect(within(failures).getAllByRole('row')[2]).toHaveTextContent('Not reported');
    expect(last(calls, '/v1/admin/analytics/breakdown')!.get('dimension')).toBe('failure_code');

    await user.selectOptions(select, 'Card network');
    expect(await screen.findByText('No payments in this period')).toBeInTheDocument();
  });

  it('shades a weekday × hour heatmap that the keyboard can walk', async () => {
    const user = userEvent.setup();
    mockFetch(base);
    renderApp('/analytics');
    const table = await screen.findByRole('table', { name: /Payments by weekday and hour/ });
    expect(within(table).getAllByRole('rowheader').map((r) => r.textContent)).toEqual(['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun']);
    expect(within(table).getAllByRole('button')).toHaveLength(168);

    const busy = within(table).getByRole('button', { name: 'Friday, 20:00–21:00 · 30 payments · 96.7% success rate · ₹3,000.00 gross' });
    const monday = within(table).getByRole('button', { name: /^Monday, 09:00–10:00 · 12 payments/ });
    expect(busy.getAttribute('style')).toContain('rgb(13, 13, 13)');
    expect(monday.getAttribute('style')).toContain('rgba(13, 13, 13, 0.46');
    expect(within(table).getByRole('button', { name: 'Monday, 10:00–11:00 · 0 payments' }).getAttribute('style') ?? '').not.toContain('rgba');

    // One tab stop; arrows move and show the tooltip.
    expect(monday).toHaveAttribute('tabindex', '0');
    act(() => monday.focus());
    expect(table).toHaveTextContent('Monday, 09:00–10:00 · 12 payments');
    await user.keyboard('{ArrowRight}');
    const next = within(table).getByRole('button', { name: 'Monday, 10:00–11:00 · 0 payments' });
    expect(next).toHaveFocus();
    expect(next).toHaveAttribute('tabindex', '0');
    expect(monday).toHaveAttribute('tabindex', '-1');
    await user.keyboard('{ArrowDown}{End}');
    expect(within(table).getByRole('button', { name: /^Tuesday, 23:00–24:00/ })).toHaveFocus();
  });

  it('shows who paid and links the top customers', async () => {
    mockFetch(base);
    renderApp('/analytics');
    const list = await screen.findByLabelText('Customers in INR');
    const stat = (label: string) => within(list).getByText(label).closest('.stat')!;
    expect(stat('Paying customers')).toHaveTextContent('40');
    expect(stat('New customers')).toHaveTextContent('25');
    expect(stat('Returning customers')).toHaveTextContent('15');
    expect(stat('Repeat rate')).toHaveTextContent('25.0%10 paid more than once');
    expect(stat('Revenue per customer')).toHaveTextContent('₹1,125.00');
    expect(stat('Average lifetime value')).toHaveTextContent('₹3,000.00');
    expect(stat('Guest share')).toHaveTextContent('10.0%10 payments without a customer');

    const table = screen.getByRole('table', { name: /Top customers by what they paid/ });
    expect(within(table).getByRole('link', { name: 'acct-42' })).toHaveAttribute('href', '/customers/cus_TOP1');
    expect(within(table).getByRole('link', { name: 'cus_TOP2' })).toHaveAttribute('href', '/customers/cus_TOP2');
    expect(within(table).getAllByRole('row')[1]).toHaveTextContent('₹9,000.00₹24,000.00');
  });

  it('shows the three funnels and what retries saved', async () => {
    mockFetch(base);
    renderApp('/analytics');
    const checkout = await screen.findByRole('region', { name: 'Checkout' });
    const steps = within(checkout).getAllByRole('listitem');
    expect(steps.map((s) => s.textContent)).toEqual(['Sessions created200 · 100.0%', 'Payment started150 · 75.0%', 'Completed120 · 60.0%']);
    expect(checkout).toHaveTextContent('Closed without a payment');
    expect(checkout).toHaveTextContent('50');

    const payments = screen.getByRole('region', { name: 'Payments' });
    expect(within(payments).getAllByRole('listitem')[1]).toHaveTextContent('Reached a provider125 · 96.2%');
    const saved = within(payments).getByText('Saved by retries/failover').closest('.funnel__note')!;
    expect(saved).toHaveTextContent('7');
    expect(payments).toHaveTextContent('Failed20');

    expect(within(screen.getByRole('region', { name: 'Payment links' })).getByText('No payment links in this period.')).toBeInTheDocument();
  });

  it('keeps the other sections when one fails, and says when there is nothing', async () => {
    mockFetch({
      ...base,
      'GET /v1/admin/analytics/revenue': { status: 500, body: { error: { type: 'api_error', code: 'internal_error', message: 'Analytics are unavailable.' } } },
      'GET /v1/admin/analytics/customers': { body: { ...CUSTOMERS, paying_customers: 0, guest_payments: 0, top_customers: [] } },
    });
    renderApp('/analytics');
    expect(await screen.findByText('Analytics are unavailable.')).toBeInTheDocument();
    expect(await screen.findByText('No paying customers in INR in this period')).toBeInTheDocument();
    expect(await screen.findByRole('table', { name: /Payments by payment method/ })).toBeInTheDocument();
    expect(screen.getByRole('region', { name: 'Checkout' })).toBeInTheDocument();
  });
});

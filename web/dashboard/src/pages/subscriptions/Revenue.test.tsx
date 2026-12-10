import { expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { MockRequest } from '../../test/utils';

const period = (start: string, end: string, over: Record<string, unknown> = {}) => ({
  start, end, mrr_start: 0, mrr_end: 0, new: 0, expansion: 0, reactivation: 0, contraction: 0, churn: 0, net_new: 0,
  subscriptions_start: 0, subscriptions_end: 0, new_subscriptions: 0, churned_subscriptions: 0, subscription_churn_rate: null, revenue_churn_rate: null, ...over,
});

const METRICS = {
  object: 'subscription_metrics',
  currency: 'INR',
  timezone: 'Asia/Kolkata',
  interval: 'month',
  from: '2026-10-31T18:30:00.000Z',
  to: '2026-12-31T18:30:00.000Z',
  current: { mrr: 549000, arr: 6588000, subscriptions: 11, customers: 9, arpu: 61000 },
  periods: [
    // November: the first subscriptions, nothing to lose yet.
    period('2026-10-31T18:30:00.000Z', '2026-11-30T18:30:00.000Z', { mrr_end: 499000, new: 499000, net_new: 499000, subscriptions_end: 10, new_subscriptions: 10 }),
    // December: growth and losses.
    period('2026-11-30T18:30:00.000Z', '2026-12-31T18:30:00.000Z', {
      mrr_start: 499000, mrr_end: 549000, new: 99800, expansion: 10000, reactivation: 4990, contraction: -15000, churn: -49790, net_new: 50000,
      subscriptions_start: 10, subscriptions_end: 11, new_subscriptions: 2, churned_subscriptions: 1, subscription_churn_rate: 0.1, revenue_churn_rate: 0.1298,
    }),
  ],
};

const movement = (id: string, kind: string, delta: number, after: number) => ({
  id, object: 'mrr_movement', subscription_id: `sub_${id}`, customer_id: 'cus_1', plan_id: 'plan_1', currency: 'INR', kind,
  mrr_delta: delta, mrr_after: after, subscriber_delta: kind === 'churn' ? -1 : kind === 'new' ? 1 : 0, status: kind === 'churn' ? 'cancelled' : 'active',
  occurred_at: '2026-12-08T05:00:00.000Z', livemode: false,
});

function movements(req: MockRequest) {
  const q = req.url.searchParams;
  if (q.get('kind') === 'churn') return { body: { ...EMPTY_LIST, data: [movement('mrrm_C', 'churn', -49790, 0)] } };
  if (q.get('starting_after') === 'mrrm_B') return { body: { ...EMPTY_LIST, data: [movement('mrrm_D', 'expansion', 10000, 59900)] } };
  return { body: { object: 'list', data: [movement('mrrm_A', 'new', 49900, 49900), movement('mrrm_B', 'contraction', -15000, 34900)], has_more: true, next_cursor: 'mrrm_B' } };
}

const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/admin/analytics/subscriptions': { body: METRICS },
  'GET /v1/admin/analytics/subscriptions/movements': movements,
};

it('is linked from the subscriptions page', async () => {
  mockFetch({ ...base, 'GET /v1/subscriptions': { body: EMPTY_LIST } });
  renderApp('/subscriptions');
  expect(await screen.findByRole('link', { name: 'Revenue' })).toHaveAttribute('href', '/subscriptions/revenue');
});

it('shows MRR now, the charts and every period with negative churn and empty rates', async () => {
  const { calls } = mockFetch(base);
  renderApp('/subscriptions/revenue');
  const tiles = await screen.findByRole('list', { name: 'Subscription revenue now' });
  const tile = (label: string) => within(tiles).getByText(label).closest('.metric')!;
  expect(tile('MRR')).toHaveTextContent('₹5,490.00');
  expect(tile('ARR')).toHaveTextContent('₹65,880.00');
  expect(tile('Active subscriptions')).toHaveTextContent('11');
  expect(tile('Active subscriptions')).toHaveTextContent('9 customers');
  expect(tile('ARPU')).toHaveTextContent('₹610.00');
  expect(screen.getByText(/What counts in MRR/).closest('.callout')).toHaveTextContent(/history starts when this server was upgraded/i);

  // The account's currency by default: the request names none, the response tells which.
  const req = calls.find((c) => c.url.pathname === '/v1/admin/analytics/subscriptions')!;
  expect(req.url.searchParams.get('interval')).toBe('month');
  expect(req.url.searchParams.has('currency')).toBe(false);

  expect(screen.getByRole('img', { name: /MRR at the end of each month \(INR\)/ })).toBeInTheDocument();
  expect(screen.getByRole('img', { name: /Movements per month \(INR\)/ })).toBeInTheDocument();
  expect(screen.getByRole('list', { name: 'Legend' })).toHaveTextContent('NewExpansionReactivationContractionChurn');

  const table = screen.getByRole('table', { name: /MRR by month in INR/ });
  const [, december, november] = within(table).getAllByRole('row');
  const cells = (row: HTMLElement) => within(row).getAllByRole('cell').map((c) => c.textContent);
  expect(cells(december!)).toEqual([
    'December 2026', '₹4,990.00', '+₹998.00', '+₹100.00', '+₹49.90', '-₹150.00', '-₹497.90', '+₹500.00', '₹5,490.00', '11+2 / −1', '10.0%', '13.0%',
  ]);
  expect(within(december!).getByText('-₹497.90')).toHaveClass('amount--negative');
  expect(cells(november!)).toEqual(['November 2026', '₹0.00', '+₹4,990.00', '₹0.00', '₹0.00', '₹0.00', '₹0.00', '+₹4,990.00', '₹4,990.00', '10+10 / −0', '—', '—']);
});

it('switches the interval and the currency', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch(base);
  renderApp('/subscriptions/revenue');
  await screen.findByRole('list', { name: 'Subscription revenue now' });
  expect(screen.getByRole('button', { name: 'Monthly' })).toHaveAttribute('aria-pressed', 'true');
  await user.click(screen.getByRole('button', { name: 'Weekly' }));
  await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/admin/analytics/subscriptions' && c.url.searchParams.get('interval') === 'week')).toBe(true));
  expect(screen.getByRole('button', { name: 'Weekly' })).toHaveAttribute('aria-pressed', 'true');
  expect(screen.getByLabelText('Currency')).toHaveDisplayValue('Account default (INR)');
  await user.selectOptions(screen.getByLabelText('Currency'), 'USD');
  await waitFor(() =>
    expect(calls.some((c) => c.url.pathname === '/v1/admin/analytics/subscriptions' && c.url.searchParams.get('currency') === 'USD' && c.url.searchParams.get('interval') === 'week')).toBe(
      true,
    ),
  );
});

it('lists recent movements, filters them by kind and loads more', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch(base);
  renderApp('/subscriptions/revenue');
  const list = await screen.findByRole('table', { name: /MRR movements in INR/ });
  const first = calls.find((c) => c.url.pathname === '/v1/admin/analytics/subscriptions/movements')!.url.searchParams;
  expect(first.get('currency')).toBe('INR');
  expect(first.get('limit')).toBe('20');
  expect(first.has('kind')).toBe(false);
  expect(within(list).getAllByRole('row')).toHaveLength(3);
  const contraction = within(list).getByRole('link', { name: 'sub_mrrm_B' }).closest('tr')!;
  expect(contraction).toHaveTextContent('Contraction');
  expect(within(contraction).getByText('-₹150.00')).toHaveClass('amount--negative');
  expect(within(list).getByRole('link', { name: 'sub_mrrm_A' })).toHaveAttribute('href', '/subscriptions/sub_mrrm_A');
  expect(within(list).getByRole('link', { name: 'sub_mrrm_A' }).closest('tr')).toHaveTextContent('+₹499.00');

  await user.click(screen.getByRole('button', { name: 'Load more' }));
  expect(await within(list).findByRole('link', { name: 'sub_mrrm_D' })).toBeInTheDocument();
  expect(calls.some((c) => c.url.searchParams.get('starting_after') === 'mrrm_B')).toBe(true);
  expect(within(list).getAllByRole('row')).toHaveLength(4);
  expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument();

  await user.selectOptions(screen.getByLabelText('Kind'), 'churn');
  await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/admin/analytics/subscriptions/movements' && c.url.searchParams.get('kind') === 'churn')).toBe(true));
  const churned = await screen.findByRole('link', { name: 'sub_mrrm_C' });
  const table = screen.getByRole('table', { name: /MRR movements in INR/ });
  expect(within(table).getAllByRole('row')).toHaveLength(2);
  expect(churned.closest('tr')).toHaveTextContent('Churn');
  expect(churned.closest('tr')).toHaveTextContent('Cancelled');
});

it('says when there is no revenue yet', async () => {
  mockFetch({
    ...base,
    'GET /v1/admin/analytics/subscriptions': { body: { ...METRICS, current: { mrr: 0, arr: 0, subscriptions: 0, customers: 0, arpu: 0 }, periods: [period(METRICS.from, METRICS.to)] } },
    'GET /v1/admin/analytics/subscriptions/movements': { body: EMPTY_LIST },
  });
  renderApp('/subscriptions/revenue');
  expect(await screen.findByText('No subscription revenue in INR yet')).toBeInTheDocument();
  expect(await screen.findByText('No movements in INR')).toBeInTheDocument();
  expect(screen.queryByRole('table', { name: /MRR by month/ })).not.toBeInTheDocument();
});

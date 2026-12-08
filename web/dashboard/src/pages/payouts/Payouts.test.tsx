import { expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';

const CONN = { id: 'conn_cf', object: 'provider_connection', provider: 'cashfree', display_name: 'Cashfree primary', environment: 'test', status: 'active', enabled_methods: ['upi'], currencies: ['INR'], limits: {}, fees: [], settings: {} };
const PAYOUT = {
  id: 'stl_1', object: 'settlement', connection_id: 'conn_cf', provider: 'cashfree', provider_settlement_id: 'CF99', state: 'paid', status: 'SUCCESS', currency: 'INR',
  gross: 100000, refunds: 20000, chargebacks: 0, fees: 1500, tax: 270, adjustments: 0, net: 78230, item_count: 2, utr: 'UTR123', settled_at: '2026-12-07T05:00:00.000Z',
  bank_status: 'unconfirmed', created_at: '2026-12-07T05:00:00.000Z', livemode: false,
};
const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: { ...EMPTY_LIST, data: [CONN] } },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
};

it('warns about late money and filters the payouts', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({
    ...base,
    'GET /v1/admin/settlements': { body: { ...EMPTY_LIST, data: [PAYOUT] } },
    'GET /v1/admin/settlements/summary': {
      body: {
        rows: [
          { connection_id: 'conn_cf', provider: 'cashfree', currency: 'INR', paid: 78230, paid_count: 1, in_transit: 0, in_transit_count: 0, failed_count: 1, missing_count: 0, waiting: 50000, waiting_count: 1, late: 50000, late_count: 1, settlement_days: 3 },
        ],
      },
    },
  });
  renderApp('/payouts');
  expect(await screen.findByText(/is in no payout after/)).toHaveTextContent('from 1 payment is in no payout after 3 days');
  expect(screen.getByText(/1 payout failed/)).toBeInTheDocument();
  expect(await screen.findByRole('link', { name: 'CF99' })).toHaveAttribute('href', '/payouts/stl_1');

  await user.selectOptions(screen.getByLabelText('Status'), 'in_transit');
  await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/admin/settlements' && c.url.searchParams.get('state') === 'in_transit')).toBe(true));
});

it('links the transactions and records the bank check', async () => {
  const user = userEvent.setup();
  let saved = PAYOUT as Record<string, unknown>;
  const { calls } = mockFetch({
    ...base,
    'GET /v1/admin/settlements/stl_1': () => ({ body: saved }),
    'GET /v1/admin/settlements/stl_1/transactions': {
      body: {
        ...EMPTY_LIST,
        data: [
          { id: 'stx_1', kind: 'payment', amount: 100000, currency: 'INR', fee: 1500, tax: 270, net: 98230, payment_id: 'pay_1' },
          { id: 'stx_2', kind: 'refund', amount: 20000, currency: 'INR', net: -20000, payment_id: 'pay_1', refund_id: 'rfnd_1' },
        ],
      },
    },
    'POST /v1/admin/settlements/stl_1/bank_check': () => {
      saved = { ...PAYOUT, bank_status: 'received', bank_note: 'HDFC statement', bank_checked_at: '2026-12-08T05:00:00.000Z', bank_checked_by: 'usr_1' };
      return { body: saved };
    },
  });
  renderApp('/payouts/stl_1');
  expect(await screen.findByRole('link', { name: 'pay_1' })).toHaveAttribute('href', '/payments/pay_1');
  expect(screen.getByRole('link', { name: 'rfnd_1' })).toHaveAttribute('href', '/refunds/rfnd_1');

  await user.click(screen.getByRole('button', { name: 'Mark as received' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText(/Note/), 'HDFC statement');
  await user.click(within(dialog).getByRole('button', { name: 'Save' }));
  expect(await screen.findByText('HDFC statement')).toBeInTheDocument();
  expect(screen.getByText('Received')).toBeInTheDocument();
  expect(calls.find((c) => c.method === 'POST' && c.url.pathname.endsWith('/bank_check'))!.body).toEqual({ status: 'received', note: 'HDFC statement' });
});

it('shows the numbers of the fee audit', async () => {
  const user = userEvent.setup();
  mockFetch({
    ...base,
    'GET /v1/admin/reconciliation/runs': { body: EMPTY_LIST },
    'GET /v1/admin/reconciliation/fee_audit': {
      body: { object: 'fee_audit', rows: [{ connection_id: 'conn_cf', provider: 'cashfree', method: 'upi', currency: 'INR', n: 42, actual_fees: 1500, estimated_fees: 1200, drift: 300 }] },
    },
  });
  renderApp('/reconciliation');
  await user.click(await screen.findByRole('tab', { name: 'Fee audit' }));
  const row = (await screen.findByRole('cell', { name: '42' })).closest('tr')!;
  expect(row).toHaveTextContent('15.00');
  expect(row).toHaveTextContent('12.00');
});

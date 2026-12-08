import { expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';

const MANDATE = {
  id: 'mdt_1', object: 'mandate', customer_id: 'cus_1', connection_id: 'conn_1', provider: 'razorpay', method: { type: 'upi' }, status: 'active',
  amount_rule: 'max', max_amount: 49900, currency: 'INR', frequency: 'monthly', created_at: '2026-12-08T05:00:00.000Z', livemode: false,
};
const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'USD', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/mandates': { body: EMPTY_LIST },
  'GET /v1/payments': { body: EMPTY_LIST },
};

it('creates a mandate and shows the link the customer approves with', async () => {
  const user = userEvent.setup();
  const url = 'https://pay.example/checkout/mandate/mdt_1?token=t';
  const { calls } = mockFetch({
    ...base,
    'POST /v1/mandates': { status: 201, body: MANDATE },
    'GET /v1/mandates/mdt_1': { body: { ...MANDATE, status: 'requires_customer_action', checkout_url: url, failure_code: 'upi_customer_declined', failure_message: 'Declined' } },
  });
  renderApp('/mandates');
  await user.click(await screen.findByRole('button', { name: 'Create mandate' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText(/Customer ID/), 'cus_1');
  await user.type(within(dialog).getByLabelText(/Limit for each debit/), '499');
  expect(within(dialog).getByLabelText('Currency')).toBeDisabled(); // UPI is always in INR
  await user.click(within(dialog).getByRole('button', { name: 'Create mandate' }));
  expect(await screen.findByText(url)).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Revoke' })).not.toBeInTheDocument();
  expect(screen.getByRole('button', { name: 'Withdraw' })).toBeInTheDocument();
  expect(screen.getByText(/The last try did not work: Declined/)).toBeInTheDocument();
  expect(calls.find((c) => c.method === 'POST')!.body).toEqual({
    customer_id: 'cus_1', method: { type: 'upi' }, amount_rule: 'max', max_amount: 49900, currency: 'INR', frequency: 'monthly',
  });
});

it('debits at most what the customer approved', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({
    ...base,
    'GET /v1/mandates/mdt_1': { body: MANDATE },
    'POST /v1/mandates/mdt_1/executions': { status: 201, body: { id: 'pay_1' } },
  });
  renderApp('/mandates/mdt_1');
  await user.click(await screen.findByRole('button', { name: 'Debit customer' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText(/Order ID/), 'december');
  const amount = within(dialog).getByLabelText(/Amount/);
  await user.type(amount, '500');
  expect(within(dialog).getByText(/The customer approved at most/)).toBeInTheDocument();
  await user.clear(amount);
  await user.type(amount, '499');
  await user.click(within(dialog).getByRole('button', { name: /^Debit / }));
  await waitFor(() => expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ amount: 49900, order_id: 'december' }));
});

it('takes no actions while the provider confirms a revocation, or from a read-only user', async () => {
  mockFetch({ ...base, 'GET /v1/mandates/mdt_1': { body: { ...MANDATE, revoke_requested_at: '2026-12-08T06:00:00.000Z' } } });
  const { unmount } = renderApp('/mandates/mdt_1');
  expect(await screen.findByText(/The provider is cancelling this mandate/)).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Debit customer' })).not.toBeInTheDocument();
  unmount();

  mockFetch({ ...base, 'GET /v1/auth/session': { body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme India', role: 'read_only' }] } }, 'GET /v1/mandates/mdt_1': { body: MANDATE } });
  renderApp('/mandates/mdt_1');
  expect(await screen.findByText('Monthly')).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Revoke' })).not.toBeInTheDocument();
});

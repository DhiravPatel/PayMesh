import { afterEach, expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { Handler, MockRequest } from '../../test/utils';

const at = '2026-12-14T05:00:00.000Z';
const SELLER_A = {
  id: 'trcp_A', object: 'transfer_recipient', connection_id: 'conn_sbx', provider_account_id: 'acc_A', name: 'Seller A', reference: 'seller-a',
  status: 'active', metadata: {}, livemode: false, created_at: at, updated_at: at,
};
const OLD = { ...SELLER_A, id: 'trcp_C', provider_account_id: 'acc_C', name: 'Old seller', reference: 'old', status: 'disabled' };
const ELSEWHERE = { ...SELLER_A, id: 'trcp_D', provider_account_id: 'acc_D', name: 'Razorpay seller', reference: 'rzp', connection_id: 'conn_rzp' };
const PLAN = { id: 'plan_1', object: 'plan', name: 'Gold', description: '', amount: 50_000, currency: 'INR', frequency: 'monthly', trial_days: 0, active: true, created_at: at };
const SUB = {
  id: 'sub_1', object: 'subscription', customer_id: 'cus_1', plan_id: 'plan_1', plan_name: 'Gold', mandate_id: 'mdt_1', status: 'active', amount: 50_000, currency: 'INR',
  frequency: 'monthly', cycles: 1, cancel_at_period_end: false, next_billing_at: '2027-01-08T05:00:00.000Z', pending_amount: 0, pending_lines: [], livemode: false, created_at: at,
};
const PAGE = {
  id: 'ppg_1', object: 'payment_page', url: 'https://pay.example/page/pottery', slug: 'pottery', status: 'active', title: 'Pottery workshop', currency: 'INR',
  items: [{ id: 'ppi_1', name: 'Place', amount_type: 'fixed', amount: 150_000, required: true, max_quantity: 4, stock: 20, sold: 0 }],
  customer_fields: { name: 'required', email: 'required', phone: 'off' }, fields: [], orders_paid: 0, amount_paid: 0, livemode: false, created_at: at, updated_at: at,
};
const page = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const as = (role: string): Handler => ({ body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme', role }] } });
const base: Record<string, Handler> = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': page({ id: 'conn_sbx', display_name: 'Sandbox', provider: 'sandbox' }, { id: 'conn_rzp', display_name: 'Razorpay', provider: 'razorpay' }),
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/transfer_recipients': page(SELLER_A, OLD, ELSEWHERE),
  'GET /v1/plans': page(PLAN),
  'GET /v1/subscriptions': { body: EMPTY_LIST },
  'GET /v1/subscriptions/sub_1': { body: SUB },
  'GET /v1/subscriptions/sub_1/charges': { body: EMPTY_LIST },
  'GET /v1/mandates/mdt_1': { body: { id: 'mdt_1', object: 'mandate', connection_id: 'conn_sbx', amount_rule: 'max', max_amount: 100_000, currency: 'INR', status: 'active' } },
  'GET /v1/payment_pages/ppg_1': { body: PAGE },
  'GET /v1/payment_page_orders': { body: EMPTY_LIST },
};
const sent = (calls: MockRequest[], method: string, path: string) => calls.find((c) => c.method === method && c.url.pathname === path)?.body;
const optionsOf = (select: HTMLElement) => within(select).getAllByRole('option').map((o) => o.textContent);

afterEach(() => {
  vi.unstubAllGlobals();
  window.sessionStorage.clear();
});

it('creates a subscription whose payments are split by percent, and not before the plan is complete', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'POST /v1/subscriptions': { status: 201, body: SUB } });
  renderApp('/subscriptions');
  await user.click(await screen.findByRole('button', { name: 'Create subscription' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(await within(dialog).findByLabelText(/Customer ID/), 'cus_1');
  await within(dialog).findByRole('option', { name: /Gold/ });
  await user.click(within(dialog).getByLabelText('Split each payment'));
  const row = await within(dialog).findByRole('group', { name: 'Transfer 1' });
  expect(within(row).queryByLabelText('Split by')).not.toBeInTheDocument(); // percentages only
  await user.click(within(dialog).getByRole('button', { name: 'Create subscription' }));
  expect(within(row).getByText('Choose who receives this transfer')).toBeInTheDocument();
  expect(sent(calls, 'POST', '/v1/subscriptions')).toBeUndefined();
  await user.selectOptions(within(row).getByLabelText(/^Recipient/), 'trcp_A');
  await user.type(within(row).getByLabelText(/^Percent/), '87.5');
  await user.click(within(dialog).getByRole('button', { name: 'Create subscription' }));
  await waitFor(() =>
    expect(sent(calls, 'POST', '/v1/subscriptions')).toEqual({
      customer_id: 'cus_1', plan_id: 'plan_1', method: { type: 'upi' }, transfers: [{ recipient_id: 'trcp_A', percent: 87.5 }],
    }),
  );
});

it('splits a subscription among recipients of the connection of its mandate, and shows a refusal on its row', async () => {
  const user = userEvent.setup();
  const refusal = { error: { type: 'invalid_request_error', code: 'parameter_invalid', message: 'the recipient trcp_A is disabled', param: 'transfers[0].recipient_id' } };
  const { calls } = mockFetch({ ...base, 'PATCH /v1/subscriptions/sub_1': { status: 400, body: refusal } });
  renderApp('/subscriptions/sub_1');
  expect(await screen.findByText(/Payments are not split/)).toBeInTheDocument();
  await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/mandates/mdt_1')).toBe(true));
  await user.click(screen.getByRole('button', { name: 'Split payments' }));
  const dialog = await screen.findByRole('dialog', { name: 'Split payments' });
  const select = await within(dialog).findByLabelText(/^Recipient/);
  await waitFor(() => expect(optionsOf(select)).toEqual(['Choose a recipient', 'Seller A (seller-a)']));
  await user.selectOptions(select, 'trcp_A');
  await user.type(within(dialog).getByLabelText(/^Percent/), '80');
  await user.click(within(dialog).getByRole('button', { name: 'Save split plan' }));
  expect((await within(dialog).findAllByText(/recipient trcp_A is disabled/i)).length).toBeGreaterThan(0);
  expect(sent(calls, 'PATCH', '/v1/subscriptions/sub_1')).toEqual({ transfers: [{ recipient_id: 'trcp_A', percent: 80 }] });
});

it('edits the plan of a subscription, with a recipient disabled since, and ends it', async () => {
  const user = userEvent.setup();
  const transfers = [{ recipient_id: 'trcp_C', percent: 12.5, on_hold: true, hold_days: 7, description: 'Share' }];
  const { calls } = mockFetch({
    ...base,
    'GET /v1/subscriptions/sub_1': { body: { ...SUB, transfers } },
    'PATCH /v1/subscriptions/sub_1': { body: SUB },
  });
  renderApp('/subscriptions/sub_1');
  expect(await screen.findByText(/12\.5% \(.*62\.50\)/)).toBeInTheDocument();
  await user.click(screen.getByRole('button', { name: 'Edit split plan' }));
  let dialog = await screen.findByRole('dialog', { name: 'Edit split plan' });
  const select = await within(dialog).findByLabelText(/^Recipient/);
  expect(select).toHaveValue('trcp_C');
  await waitFor(() => expect(optionsOf(select)).toContain('Old seller (disabled)'));
  expect(within(dialog).getByLabelText(/^Percent/)).toHaveValue('12.5');
  await user.selectOptions(select, 'trcp_A');
  await user.click(within(dialog).getByRole('button', { name: 'Save split plan' }));
  await waitFor(() =>
    expect(sent(calls, 'PATCH', '/v1/subscriptions/sub_1')).toEqual({
      transfers: [{ recipient_id: 'trcp_A', percent: 12.5, on_hold: true, hold_days: 7, description: 'Share' }],
    }),
  );
  await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  calls.length = 0;
  await user.click(screen.getByRole('button', { name: 'Stop splitting' }));
  dialog = await screen.findByRole('dialog', { name: 'Stop splitting' });
  await user.click(within(dialog).getByRole('button', { name: 'Stop splitting' }));
  await waitFor(() => expect(sent(calls, 'PATCH', '/v1/subscriptions/sub_1')).toEqual({ transfers: null }));
});

it('splits the orders of a payment page among recipients of any one connection', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'PATCH /v1/payment_pages/ppg_1': { body: PAGE } });
  renderApp('/payment-pages/ppg_1');
  expect(await screen.findByText(/Orders are not split/)).toBeInTheDocument();
  await user.click(screen.getByRole('button', { name: 'Split payments' }));
  const dialog = await screen.findByRole('dialog', { name: 'Split payments' });
  const select = await within(dialog).findByLabelText(/^Recipient/);
  await waitFor(() => expect(optionsOf(select)).toEqual(['Choose a recipient', 'Seller A (seller-a) · Sandbox', 'Razorpay seller (rzp) · Razorpay']));
  await user.selectOptions(select, 'trcp_D');
  await user.type(within(dialog).getByLabelText(/^Percent/), '10');
  await user.click(within(dialog).getByRole('button', { name: 'Save split plan' }));
  await waitFor(() => expect(sent(calls, 'PATCH', '/v1/payment_pages/ppg_1')).toEqual({ transfers: [{ recipient_id: 'trcp_D', percent: 10 }] }));
});

it('shows a plan without offering to change it to a viewer, or once the subscription ended', async () => {
  const transfers = [{ recipient_id: 'trcp_A', percent: 80 }];
  mockFetch({ ...base, 'GET /v1/auth/session': as('viewer'), 'GET /v1/payment_pages/ppg_1': { body: { ...PAGE, transfers } } });
  const { unmount } = renderApp('/payment-pages/ppg_1');
  expect(await screen.findByText('80%')).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Edit split plan' })).not.toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Stop splitting' })).not.toBeInTheDocument();
  unmount();
  mockFetch({ ...base, 'GET /v1/subscriptions/sub_1': { body: { ...SUB, status: 'cancelled', transfers } } });
  renderApp('/subscriptions/sub_1');
  expect(await screen.findByText(/80% \(.*400\.00\)/)).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Edit split plan' })).not.toBeInTheDocument();
});

const SOLD_FOR = {
  ...PAGE,
  items: [
    { ...PAGE.items[0], transfers: [{ recipient_id: 'trcp_C', percent: 90 }] }, // disabled since
    { id: 'ppi_2', name: 'Apron', amount_type: 'fixed', amount: 40_000, required: false, max_quantity: 1, stock: null, sold: 0 },
  ],
};

it('shows how the items of a page are split, next to the plan of the page', async () => {
  mockFetch({ ...base, 'GET /v1/payment_pages/ppg_1': { body: { ...SOLD_FOR, transfers: [{ recipient_id: 'trcp_A', percent: 25 }] } } });
  renderApp('/payment-pages/ppg_1');
  const items = await screen.findByRole('region', { name: 'Items' });
  expect((await within(items).findByRole('link', { name: 'Old seller' })).closest('tr')).toHaveTextContent('90% to Old seller');
  expect(within(items).getByText('Apron').closest('tr')).toHaveTextContent('As the page');
  expect(screen.getByRole('region', { name: 'Split plan' })).toHaveTextContent('For the items without a split of their own');
});

it('does not send the plans of items when something else of them changes', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'GET /v1/payment_pages/ppg_1': { body: SOLD_FOR }, 'PATCH /v1/payment_pages/ppg_1': { body: SOLD_FOR } });
  renderApp('/payment-pages/ppg_1/edit');
  const item = await screen.findByRole('group', { name: 'Item 1' });
  await user.type(within(item).getByLabelText(/^Name/), 's');
  await user.click(screen.getByRole('button', { name: 'Save changes' }));
  await waitFor(() =>
    expect(sent(calls, 'PATCH', '/v1/payment_pages/ppg_1')).toEqual({
      items: [expect.objectContaining({ id: 'ppi_1', name: 'Places' }), expect.objectContaining({ id: 'ppi_2' })],
    }),
  );
  expect(JSON.stringify(sent(calls, 'PATCH', '/v1/payment_pages/ppg_1'))).not.toContain('transfers');
});

it('gives an item a split of its own, marks what is missing, and shows a refusal on its row', async () => {
  const user = userEvent.setup();
  const refusal = { status: 400, body: { error: { type: 'invalid_request_error', code: 'invalid_request', message: 'the recipient is disabled', param: 'items[1].transfers[0].recipient_id' } } };
  const { calls } = mockFetch({ ...base, 'GET /v1/payment_pages/ppg_1': { body: SOLD_FOR }, 'PATCH /v1/payment_pages/ppg_1': refusal });
  renderApp('/payment-pages/ppg_1/edit');
  const [first, second] = [await screen.findByRole('group', { name: 'Item 1' }), screen.getByRole('group', { name: 'Item 2' })];
  await user.click(within(first).getByLabelText(/^Split this item/)); // ends this one
  await user.click(within(second).getByLabelText(/^Split this item/));
  const row = await within(second).findByRole('group', { name: 'Transfer 1' });
  await user.click(screen.getByRole('button', { name: 'Save changes' }));
  expect(within(row).getByText('Choose who receives this transfer')).toBeInTheDocument();
  expect(screen.getByText(/One field has a problem/)).toBeInTheDocument();
  expect(sent(calls, 'PATCH', '/v1/payment_pages/ppg_1')).toBeUndefined();
  await user.selectOptions(within(row).getByLabelText(/^Recipient/), 'trcp_A');
  await user.type(within(row).getByLabelText(/^Percent/), '62.5');
  await user.click(screen.getByRole('button', { name: 'Save changes' }));
  expect(await within(row).findByText('The recipient is disabled')).toBeInTheDocument();
  expect(sent(calls, 'PATCH', '/v1/payment_pages/ppg_1')).toEqual({
    items: [expect.objectContaining({ id: 'ppi_1', transfers: null }), expect.objectContaining({ id: 'ppi_2', transfers: [{ recipient_id: 'trcp_A', percent: 62.5 }] })],
  });
});

import { afterEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { Handler, MockRequest } from '../../test/utils';
import { emptyPlanRow, planErrorOf, planHoldText, planShareText, readPercent, readPlan } from './plan';
import type { PlanRowDraft } from './plan';

const at = '2026-12-14T05:00:00.000Z';
const SELLER_A = {
  id: 'trcp_A', object: 'transfer_recipient', connection_id: 'conn_sbx', provider_account_id: 'acc_A', name: 'Seller A', reference: 'seller-a',
  status: 'active', metadata: {}, livemode: false, created_at: at, updated_at: at,
};
const SELLER_B = { ...SELLER_A, id: 'trcp_B', provider_account_id: 'acc_B', name: 'Seller B', reference: undefined };
const OLD = { ...SELLER_A, id: 'trcp_C', provider_account_id: 'acc_C', name: 'Old seller', reference: 'old', status: 'disabled' };
const ELSEWHERE = { ...SELLER_A, id: 'trcp_D', provider_account_id: 'acc_D', name: 'Razorpay seller', reference: 'rzp', connection_id: 'conn_rzp' };
const PLAN_ITEMS = [
  { recipient_id: 'trcp_A', percent: 87.5, description: 'Seller share' },
  { recipient_id: 'trcp_B', amount: 2_000, on_hold: true, hold_days: 7 },
];
const LINK = {
  id: 'plink_1', object: 'payment_link', url: 'https://pay.example/l/abc', amount: 50_000, currency: 'INR', description: 'Handmade lamp', status: 'active',
  max_uses: null, use_count: 0, emailed_at: null, expires_at: null, created_at: at, reference: 'LAMP-1', customer_notify: null, accept_partial: false,
  amount_paid: 0, transfers: PLAN_ITEMS,
};
const PAYMENT = {
  id: 'pay_1', object: 'payment', order_id: 'ORDER-1', amount: 50_000, currency: 'INR', status: 'succeeded', amount_captured: 50_000,
  amount_capturable: 0, amount_refunded: 0, amount_refund_pending: 0, refund_status: 'none', outcome_uncertain: false, late_success: false,
  metadata: {}, capture_method: 'automatic', connection_id: 'conn_sbx', provider: 'sandbox', created_at: at, updated_at: at, livemode: false,
};
const WAITING = { ...PAYMENT, id: 'pay_2', status: 'requires_action', amount_captured: 0 };
const PLAN = {
  object: 'transfer_plan', payment_id: 'pay_1', status: 'pending', transfers: PLAN_ITEMS, transfer_ids: [], livemode: false, created_at: at, updated_at: at,
};
const XFR = {
  id: 'xfr_1', object: 'transfer', payment_id: 'pay_1', recipient_id: 'trcp_A', amount: 43_750, currency: 'INR', status: 'processed', amount_reversed: 0,
  on_hold: false, hold_until: null, description: 'Seller share', metadata: { transfer_plan: 'pay_1' }, livemode: false, created_at: at,
};
const page = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const as = (role: string): Handler => ({ body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme', role }] } });
const base: Record<string, Handler> = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': page({ id: 'conn_sbx', display_name: 'Sandbox', provider: 'sandbox' }, { id: 'conn_rzp', display_name: 'Razorpay', provider: 'razorpay' }),
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/transfer_recipients': page(SELLER_A, SELLER_B, OLD, ELSEWHERE),
  'GET /v1/payment_links': { body: EMPTY_LIST },
  'GET /v1/payment_links/plink_1': { body: LINK },
  'GET /v1/payments': { body: EMPTY_LIST },
  'GET /v1/payments/pay_1': { body: PAYMENT },
  'GET /v1/payments/pay_1/timeline': { body: { entries: [] } },
  'GET /v1/payments/pay_2': { body: WAITING },
  'GET /v1/payments/pay_2/timeline': { body: { entries: [] } },
  'GET /v1/transfers': { body: EMPTY_LIST },
};
const sent = (calls: MockRequest[], method: string, path: string) => calls.find((c) => c.method === method && c.url.pathname === path)?.body;
const row = (over: Partial<PlanRowDraft>): PlanRowDraft => ({ ...emptyPlanRow(), ...over });
const CONN: Record<string, string> = { trcp_A: 'conn_sbx', trcp_B: 'conn_sbx', trcp_D: 'conn_rzp' };
const opts = { currency: 'INR', connectionOf: (id: string) => CONN[id], connectionName: (id: string) => (id === 'conn_sbx' ? 'Sandbox' : id) };

afterEach(() => {
  vi.unstubAllGlobals();
  window.sessionStorage.clear();
});

describe('the split plan editor', () => {
  it('checks percents: above 0, at most 100, at most two decimals', () => {
    expect(readPercent('87.5')).toBe(8750);
    expect(readPercent('0.01')).toBe(1);
    expect(readPercent('100.00')).toBe(10_000);
    expect(readPercent('')).toBe('Enter a percent');
    expect(readPercent('12.345')).toBe('At most two decimals');
    expect(readPercent('0')).toBe('Above 0 and at most 100');
    expect(readPercent('100.01')).toBe('Above 0 and at most 100');
    expect(readPercent('-5')).toBe('Enter a percent, such as 12.5');
    expect(readPercent('1e2')).toBe('Enter a percent, such as 12.5');
    const check = readPlan([row({ recipient: 'trcp_A', percent: '33.333' })], opts);
    expect(check.errors).toEqual([{ percent: 'At most two decimals' }]);
    expect(check.invalid).toBe(true);
  });

  it('takes recipients of one connection only', () => {
    const check = readPlan([row({ recipient: 'trcp_A', percent: '10' }), row({ recipient: 'trcp_D', percent: '10' }), row({ recipient: 'trcp_B', percent: '10' })], opts);
    expect(check.errors[0]).toEqual({});
    expect(check.errors[1]!.recipient_id).toBe('All recipients must be of one connection (Sandbox), where the payment is captured');
    expect(check.errors[2]).toEqual({});
    expect(readPlan([row({ percent: '10' })], opts).errors[0]!.recipient_id).toBe('Choose who receives this transfer');
  });

  it('takes hold days only with a hold, from 0 to 365', () => {
    expect(readPlan([row({ recipient: 'trcp_A', percent: '10', holdDays: '7' })], opts).errors[0]).toEqual({ hold_days: 'Only for a transfer on hold' });
    expect(readPlan([row({ recipient: 'trcp_A', percent: '10', onHold: true, holdDays: '366' })], opts).errors[0]).toEqual({ hold_days: 'Whole days from 0 to 365' });
    expect(readPlan([row({ recipient: 'trcp_A', percent: '10', onHold: true, holdDays: '1.5' })], opts).errors[0]).toEqual({ hold_days: 'Whole days from 0 to 365' });
    // 0 or nothing: held until released.
    expect(readPlan([row({ recipient: 'trcp_A', percent: '10', onHold: true, holdDays: '0' })], opts).body).toEqual([{ recipient_id: 'trcp_A', percent: 10, on_hold: true }]);
    expect(readPlan([row({ recipient: 'trcp_A', percent: '10', onHold: true, holdDays: '365' })], opts).body[0]!.hold_days).toBe(365);
  });

  it('takes only percents when the amount varies, whatever a row was set to', () => {
    const rows = [row({ recipient: 'trcp_A', by: 'amount', amount: '20', percent: '' })];
    expect(readPlan(rows, opts).body).toEqual([{ recipient_id: 'trcp_A', amount: 2000 }]);
    const check = readPlan(rows, { ...opts, percentOnly: true });
    expect(check.errors[0]).toEqual({ percent: 'Enter a percent' });
    expect(readPlan([row({ ...rows[0], percent: '12.5' })], { ...opts, percentOnly: true }).body).toEqual([{ recipient_id: 'trcp_A', percent: 12.5 }]);
  });

  it('adds up the transfers, with what stays with the merchant, and refuses more than the payment', () => {
    const rows = [row({ recipient: 'trcp_A', percent: '87.5' }), row({ recipient: 'trcp_B', by: 'amount', amount: '20' })];
    const check = readPlan(rows, { ...opts, amount: 50_000 });
    expect(check).toMatchObject({ fixed: 2000, bps: 8750, toRecipients: 45_750, kept: 4250, problem: null, invalid: false });
    expect(readPlan(rows, opts)).toMatchObject({ toRecipients: null, kept: null, problem: null });
    expect(readPlan(rows, { ...opts, amount: 10_000 }).problem).toMatch(/^The transfers come to .*107\.50, more than the .*100\.00 of the payment\.$/);
    expect(readPlan([row({ recipient: 'trcp_A', percent: '60' }), row({ recipient: 'trcp_B', percent: '40.01' })], opts).problem).toBe('The percents add up to 100.01%, more than 100%.');
    // Each percentage is rounded down to the paisa.
    expect(readPlan([row({ recipient: 'trcp_A', percent: '33.33' })], { ...opts, amount: 999 }).toRecipients).toBe(332);
  });

  it('places the refusals of the server and describes planned transfers', () => {
    expect(planErrorOf('transfers[2].percent')).toEqual({ row: 2, field: 'percent' });
    expect(planErrorOf('transfers[1]')).toEqual({ row: 1, field: null });
    expect(planErrorOf('transfers')).toEqual({ row: null, field: null });
    expect(planErrorOf('amount')).toBeNull();
    expect(planShareText({ recipient_id: 'trcp_A', percent: 87.5 }, 'INR', 50_000)).toMatch(/^87\.5% \(.*437\.50\)$/);
    expect(planShareText({ recipient_id: 'trcp_A', percent: 87.5 }, 'INR')).toBe('87.5%');
    expect(planShareText({ recipient_id: 'trcp_A', amount: 2000 }, 'INR')).toMatch(/20\.00$/);
    expect(planHoldText({ on_hold: true, hold_days: 7 })).toBe('Released 7 days after the transfer');
    expect(planHoldText({ on_hold: true })).toBe('Until released');
    expect(planHoldText({})).toBe('No');
  });
});

/** Opens the create dialog and turns on the split. */
async function openSplit(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole('button', { name: 'Create link' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText(/^Amount/), '500');
  await user.click(within(dialog).getByLabelText('Split each payment'));
  await within(dialog).findByRole('group', { name: 'Transfer 1' });
  return dialog;
}

describe('payment links with a split plan', () => {
  it('creates a link that splits each payment among recipients of one connection', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/payment_links': { status: 201, body: LINK } });
    renderApp('/payment-links');
    const dialog = await openSplit(user);
    const first = within(dialog).getByRole('group', { name: 'Transfer 1' });
    // Disabled recipients are not offered; the connection is named when there are several.
    const options = within(within(first).getByLabelText(/^Recipient/)).getAllByRole('option').map((o) => o.textContent);
    expect(options).toEqual(['Choose a recipient', 'Seller A (seller-a) · Sandbox', 'Seller B · Sandbox', 'Razorpay seller (rzp) · Razorpay']);
    await user.selectOptions(within(first).getByLabelText(/^Recipient/), 'trcp_A');
    await user.type(within(first).getByLabelText(/^Percent/), '87.555');
    expect(within(first).getByText('At most two decimals')).toBeInTheDocument();
    await user.clear(within(first).getByLabelText(/^Percent/));
    await user.type(within(first).getByLabelText(/^Percent/), '87.5');
    await user.type(within(first).getByLabelText(/^Description/), 'Seller share');

    await user.click(within(dialog).getByRole('button', { name: 'Add another transfer' }));
    const second = within(dialog).getByRole('group', { name: 'Transfer 2' });
    await user.selectOptions(within(second).getByLabelText(/^Recipient/), 'trcp_D');
    expect(within(second).getByText(/All recipients must be of one connection \(Sandbox\)/)).toBeInTheDocument();
    await user.selectOptions(within(second).getByLabelText(/^Recipient/), 'trcp_B');
    await user.selectOptions(within(second).getByLabelText('Split by'), 'amount');
    await user.type(within(second).getByLabelText(/^Amount/), '20');
    // Hold days only with a hold.
    expect(within(second).getByLabelText(/Release after days/)).toBeDisabled();
    await user.click(within(second).getByLabelText('On hold'));
    await user.type(within(second).getByLabelText(/Release after days/), '7');
    expect(within(dialog).getByText(/These transfers:/).closest('p')).toHaveTextContent(
      /These transfers: .*20\.00 and 87\.5% of each payment\. Of .*500\.00: .*457\.50 to the recipients, .*42\.50 stays with you\./,
    );

    await user.click(within(dialog).getByRole('button', { name: 'Create payment link' }));
    await waitFor(() =>
      expect(sent(calls, 'POST', '/v1/payment_links')).toEqual({
        amount: 50_000,
        currency: 'INR',
        transfers: [
          { recipient_id: 'trcp_A', percent: 87.5, description: 'Seller share' },
          { recipient_id: 'trcp_B', amount: 2000, on_hold: true, hold_days: 7 },
        ],
      }),
    );
  });

  it('sends nothing until every transfer has a recipient and a share, and shows the refusals of the server on their row', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'POST /v1/payment_links': {
        status: 400,
        body: { error: { type: 'invalid_request_error', code: 'parameter_invalid', param: 'transfers[0].recipient_id', message: 'the recipient is disabled' } },
      },
    });
    renderApp('/payment-links');
    const dialog = await openSplit(user);
    const first = within(dialog).getByRole('group', { name: 'Transfer 1' });
    // Nothing is marked before the first try.
    expect(within(first).queryByRole('alert')).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Create payment link' }));
    expect(await within(first).findByText('Choose who receives this transfer')).toBeInTheDocument();
    expect(within(first).getByText('Enter a percent')).toBeInTheDocument();
    expect(calls.some((c) => c.method === 'POST')).toBe(false);

    await user.selectOptions(within(first).getByLabelText(/^Recipient/), 'trcp_A');
    await user.type(within(first).getByLabelText(/^Percent/), '10');
    await user.click(within(dialog).getByRole('button', { name: 'Create payment link' }));
    expect(await within(first).findByText('The recipient is disabled')).toBeInTheDocument();
    expect(within(first).getByLabelText(/^Recipient/)).toHaveAttribute('aria-invalid', 'true');
    // A change clears it.
    await user.type(within(first).getByLabelText(/^Percent/), '0');
    expect(within(first).queryByText('The recipient is disabled')).not.toBeInTheDocument();
  });

  it('takes only percents for a link paid in parts', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/payment_links': { status: 201, body: LINK } });
    renderApp('/payment-links');
    const dialog = await openSplit(user);
    const first = within(dialog).getByRole('group', { name: 'Transfer 1' });
    expect(within(first).getByLabelText('Split by')).toBeInTheDocument();
    await user.click(within(dialog).getByLabelText('Let the customer pay in parts'));
    expect(within(first).queryByLabelText('Split by')).not.toBeInTheDocument();
    expect(within(first).queryByLabelText(/^Amount/)).not.toBeInTheDocument();
    expect(within(dialog).getByText(/The amount of these payments varies/)).toBeInTheDocument();
    await user.selectOptions(within(first).getByLabelText(/^Recipient/), 'trcp_A');
    await user.type(within(first).getByLabelText(/^Percent/), '12.5');
    expect(within(dialog).getByText(/These transfers:/).closest('p')).toHaveTextContent('12.5% of each payment. The rest of each payment stays with you.');
    await user.click(within(dialog).getByRole('button', { name: 'Create payment link' }));
    await waitFor(() =>
      expect(sent(calls, 'POST', '/v1/payment_links')).toEqual({
        amount: 50_000,
        currency: 'INR',
        accept_partial: true,
        transfers: [{ recipient_id: 'trcp_A', percent: 12.5 }],
      }),
    );
  });

  it('shows the split plan of a link', async () => {
    mockFetch(base);
    renderApp('/payment-links/plink_1');
    const section = await screen.findByRole('region', { name: 'Split plan' });
    expect(section).toHaveTextContent('Customers who already continued to the payment keep the plan they started with');
    const a = (await within(section).findByRole('link', { name: 'Seller A' })).closest('tr')!;
    expect(within(a).getByRole('link', { name: 'Seller A' })).toHaveAttribute('href', '/transfers/recipients/trcp_A');
    expect(a).toHaveTextContent(/87\.5% \(.*437\.50\)/);
    expect(a).toHaveTextContent('No');
    expect(a).toHaveTextContent('Seller share');
    const b = within(section).getByRole('link', { name: 'Seller B' }).closest('tr')!;
    expect(b).toHaveTextContent(/20\.00/);
    expect(b).toHaveTextContent('Released 7 days after the transfer');
  });

  it('marks split links in the list, and says when a link is not split', async () => {
    mockFetch({ ...base, 'GET /v1/payment_links': page(LINK, { ...LINK, id: 'plink_2', reference: 'PLAIN', transfers: undefined }), 'GET /v1/payment_links/plink_2': { body: { ...LINK, id: 'plink_2', transfers: undefined } } });
    const view = renderApp('/payment-links');
    expect((await screen.findByText('LAMP-1')).closest('tr')).toHaveTextContent('Split among 2 recipients');
    expect(screen.getByText('PLAIN').closest('tr')).not.toHaveTextContent('Split');
    view.unmount();
    renderApp('/payment-links/plink_2');
    expect(await screen.findByRole('region', { name: 'Split plan' })).toHaveTextContent('Payments of this link are not split');
  });

  it('changes the plan of a link, fixed amounts too, and ends it', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'PATCH /v1/payment_links/plink_1': { body: LINK } });
    renderApp('/payment-links/plink_1');
    await user.click(await screen.findByRole('button', { name: 'Edit split plan' }));
    const dialog = await screen.findByRole('dialog', { name: 'Edit split plan' });
    const second = await within(dialog).findByRole('group', { name: 'Transfer 2' });
    const amount = within(second).getByLabelText(/^Amount/);
    expect(amount).toHaveValue('20.00');
    await user.clear(amount);
    await user.type(amount, '600');
    expect(dialog).toHaveTextContent(/more than the .*500\.00 of the payment/);
    await user.clear(amount);
    await user.type(amount, '25');
    await user.click(within(dialog).getByRole('button', { name: 'Save split plan' }));
    await waitFor(() =>
      expect(sent(calls, 'PATCH', '/v1/payment_links/plink_1')).toEqual({
        transfers: [expect.objectContaining({ recipient_id: 'trcp_A', percent: 87.5 }), expect.objectContaining({ recipient_id: 'trcp_B', amount: 2500, on_hold: true, hold_days: 7 })],
      }),
    );
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    await user.click(screen.getByRole('button', { name: 'Stop splitting' }));
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Stop splitting' }));
    await waitFor(() => expect(calls.filter((c) => c.method === 'PATCH').map((c) => c.body)).toContainEqual({ transfers: null }));
  });

  it('splits a link whose amount varies by percent only, and a completed one no more', async () => {
    const user = userEvent.setup();
    mockFetch({ ...base, 'GET /v1/payment_links/plink_1': { body: { ...LINK, accept_partial: true, transfers: undefined } }, 'GET /v1/payment_links/plink_2': { body: { ...LINK, id: 'plink_2', status: 'completed' } } });
    const view = renderApp('/payment-links/plink_1');
    await user.click(await screen.findByRole('button', { name: 'Split payments' }));
    const dialog = await screen.findByRole('dialog', { name: 'Split payments' });
    await within(dialog).findByLabelText(/^Percent/);
    expect(within(dialog).queryByLabelText('Split by')).not.toBeInTheDocument();
    view.unmount();
    renderApp('/payment-links/plink_2');
    expect(await screen.findByRole('region', { name: 'Split plan' })).toHaveTextContent('87.5%');
    expect(screen.queryByRole('button', { name: 'Edit split plan' })).not.toBeInTheDocument();
  });

  it('offers the split only to those who may create links', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('support') });
    renderApp('/payment-links');
    expect(await screen.findByRole('heading', { name: 'Payment links' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Create link' })).not.toBeInTheDocument();
  });
});

describe('the split plan of a payment', () => {
  it('shows a plan waiting for the capture, without the transfer form', async () => {
    mockFetch({ ...base, 'GET /v1/payments/pay_2/transfer_plan': { body: { ...PLAN, payment_id: 'pay_2' } } });
    renderApp('/payments/pay_2');
    const plan = await screen.findByRole('region', { name: /Split plan/ });
    expect(screen.getByRole('region', { name: 'Transfers' })).toContainElement(plan);
    expect(plan).toHaveTextContent('Pending');
    expect(plan).toHaveTextContent('Waits for the capture');
    // Not captured: the percent is shown alone.
    const a = (await within(plan).findByRole('link', { name: 'Seller A' })).closest('tr')!;
    expect(a).toHaveTextContent('87.5%');
    expect(a).not.toHaveTextContent('437.50');
    expect(within(plan).getByRole('link', { name: 'Seller B' }).closest('tr')).toHaveTextContent('Released 7 days after the transfer');
    expect(screen.queryByText(/is left to transfer/)).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Transfer' })).not.toBeInTheDocument();
  });

  it('links the transfers of a plan that is done, and keeps the transfer form', async () => {
    mockFetch({
      ...base,
      'GET /v1/payments/pay_1/transfer_plan': { body: { ...PLAN, status: 'done', transfer_ids: ['xfr_1', 'xfr_2'] } },
      'GET /v1/transfers': page(XFR),
    });
    renderApp('/payments/pay_1');
    const plan = await screen.findByRole('region', { name: /Split plan/ });
    expect(plan).toHaveTextContent('Done');
    expect(within(plan).getByRole('link', { name: 'xfr_1' })).toHaveAttribute('href', '/transfers/xfr_1');
    expect(within(plan).getByRole('link', { name: 'xfr_2' })).toHaveAttribute('href', '/transfers/xfr_2');
    // Captured: what a percent came to.
    expect((await within(plan).findByRole('link', { name: 'Seller A' })).closest('tr')).toHaveTextContent(/87\.5% \(.*437\.50\)/);
    const section = screen.getByRole('region', { name: 'Transfers' });
    expect(await within(section).findByText(/is left to transfer/)).toHaveTextContent('₹62.50 of the captured ₹500.00 is left to transfer.');
    expect(within(section).getByRole('button', { name: 'Transfer' })).toBeInTheDocument();
  });

  it('shows why a plan failed', async () => {
    mockFetch({
      ...base,
      'GET /v1/payments/pay_1/transfer_plan': { body: { ...PLAN, status: 'failed', failure_message: 'the recipient is disabled' } },
    });
    renderApp('/payments/pay_1');
    const plan = await screen.findByRole('region', { name: /Split plan/ });
    expect(plan).toHaveTextContent('Failed');
    expect(within(plan).getByText(/The split plan could not be carried out/)).toHaveTextContent('The split plan could not be carried out: the recipient is disabled.');
    expect(plan.querySelector('.callout--danger')).not.toBeNull();
    expect(screen.getByRole('region', { name: 'Transfers' })).toHaveTextContent('Transfer by hand');
  });

  it('says when a plan was skipped', async () => {
    mockFetch({
      ...base,
      'GET /v1/payments/pay_2': { body: { ...WAITING, status: 'expired' } },
      'GET /v1/payments/pay_2/transfer_plan': { body: { ...PLAN, payment_id: 'pay_2', status: 'skipped', failure_message: 'the payment was not captured' } },
    });
    renderApp('/payments/pay_2');
    const plan = await screen.findByRole('region', { name: /Split plan/ });
    expect(plan).toHaveTextContent('Skipped');
    expect(plan).toHaveTextContent('Skipped: the payment was not captured. Nothing was transferred.');
  });

  it('shows no plan for a payment without one (404)', async () => {
    const { calls } = mockFetch(base);
    const view = renderApp('/payments/pay_1');
    const section = await screen.findByRole('region', { name: 'Transfers' });
    expect(await within(section).findByText(/is left to transfer/)).toBeInTheDocument();
    expect(calls.some((c) => c.url.pathname === '/v1/payments/pay_1/transfer_plan')).toBe(true);
    expect(within(section).queryByRole('region', { name: /Split plan/ })).not.toBeInTheDocument();
    expect(within(section).queryByRole('alert')).not.toBeInTheDocument();
    view.unmount();
    // An uncaptured payment without a plan has no transfers section at all.
    renderApp('/payments/pay_2');
    expect(await screen.findByRole('region', { name: 'Summary' })).toBeInTheDocument();
    await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/payments/pay_2/transfer_plan')).toBe(true));
    expect(screen.queryByRole('region', { name: 'Transfers' })).not.toBeInTheDocument();
  });
});

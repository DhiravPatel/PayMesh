import { expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';

const at = '2026-12-08T05:00:00.000Z';
const PLAN = { id: 'plan_1', object: 'plan', name: 'Gold', description: '', amount: 49900, currency: 'INR', frequency: 'monthly', trial_days: 0, active: true, created_at: at };
const SUB = {
  id: 'sub_1', object: 'subscription', customer_id: 'cus_1', plan_id: 'plan_1', plan_name: 'Gold', mandate_id: 'mdt_1', status: 'active', amount: 49900, currency: 'INR',
  frequency: 'monthly', cycles: 1, cancel_at_period_end: false, next_billing_at: '2027-01-08T05:00:00.000Z', pending_amount: 0, pending_lines: [], livemode: false, created_at: at,
};
const CHARGE = { id: 'sch_1', object: 'subscription_charge', cycle: 1, period_start: at, period_end: at, amount: 49900, currency: 'INR', lines: [], status: 'unpaid', attempts: 4, payment_id: 'pay_1' };
const PLATINUM = { ...PLAN, id: 'plan_2', name: 'Platinum', amount: 80000 };
const MANDATE = { id: 'mdt_1', object: 'mandate', amount_rule: 'max', max_amount: 100000, currency: 'INR', status: 'active' };
const LINES = [
  { description: 'Unused time on Gold (24 Dec – 7 Jan 2027)', amount: -24145 },
  { description: 'Remaining time on Platinum (24 Dec – 7 Jan 2027)', amount: 38710 },
];
const page = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/subscriptions': { body: EMPTY_LIST },
  'GET /v1/subscriptions/sub_1/charges': { body: EMPTY_LIST },
  'GET /v1/plans': page(PLAN),
};

it('creates a plan', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'GET /v1/plans': { body: EMPTY_LIST }, 'POST /v1/plans': { status: 201, body: PLAN } });
  renderApp('/subscriptions/plans');
  await user.click(await screen.findByRole('button', { name: 'Create plan' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText(/Name/), 'Gold');
  await user.type(within(dialog).getByLabelText(/Amount/), '499');
  await user.type(within(dialog).getByLabelText(/Free trial/), '14');
  await user.click(within(dialog).getByRole('button', { name: 'Create plan' }));
  await waitFor(() => expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ name: 'Gold', amount: 49900, currency: 'INR', frequency: 'monthly', trial_days: 14 }));
});

it('creates a daily plan, and says how a daily plan is paid by UPI', async () => {
  const user = userEvent.setup();
  const MILK = { ...PLAN, id: 'plan_3', name: 'Milk', amount: 4900, frequency: 'daily' };
  const { calls } = mockFetch({ ...base, 'GET /v1/plans': { body: EMPTY_LIST }, 'POST /v1/plans': { status: 201, body: MILK } });
  const { unmount } = renderApp('/subscriptions/plans');
  await user.click(await screen.findByRole('button', { name: 'Create plan' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText(/Name/), 'Milk');
  await user.type(within(dialog).getByLabelText(/Amount/), '49');
  await user.selectOptions(within(dialog).getByLabelText(/Billed/), 'Every day');
  expect(within(dialog).getByText(/Each payment gets its own invoice/)).toBeInTheDocument();
  await user.click(within(dialog).getByRole('button', { name: 'Create plan' }));
  await waitFor(() => expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ name: 'Milk', amount: 4900, currency: 'INR', frequency: 'daily' }));
  unmount();

  mockFetch({ ...base, 'GET /v1/plans': page(MILK, PLAN) });
  renderApp('/subscriptions');
  await user.click(await screen.findByRole('button', { name: 'Create subscription' }));
  const sub = await screen.findByRole('dialog');
  expect(await within(sub).findByRole('option', { name: 'Milk, ₹49.00 daily' })).toBeInTheDocument();
  expect(within(sub).getByText(/a daily UPI AutoPay mandate would take each payment a day late/)).toBeInTheDocument();
  await user.selectOptions(within(sub).getByLabelText(/^Plan/), 'plan_1');
  expect(within(sub).queryByText(/a day late/)).not.toBeInTheDocument();
});

it('subscribes a customer and shows the approval link', async () => {
  const user = userEvent.setup();
  const url = 'https://pay.example/checkout/mandate/mdt_1?token=t';
  const { calls } = mockFetch({
    ...base,
    'POST /v1/subscriptions': { status: 201, body: SUB },
    'GET /v1/subscriptions/sub_1': { body: { ...SUB, status: 'incomplete', next_billing_at: undefined, checkout_url: url } },
  });
  renderApp('/subscriptions');
  await user.click(await screen.findByRole('button', { name: 'Create subscription' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(await within(dialog).findByLabelText(/Customer ID/), 'cus_1');
  expect(await within(dialog).findByRole('option', { name: /Gold/ })).toBeInTheDocument();
  expect(within(dialog).queryByRole('option', { name: /SEPA/ })).not.toBeInTheDocument(); // euro only
  await user.type(within(dialog).getByLabelText(/Number of payments/), '12');
  await user.click(within(dialog).getByRole('button', { name: 'Create subscription' }));
  expect(await screen.findByText(url)).toBeInTheDocument();
  expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ customer_id: 'cus_1', plan_id: 'plan_1', method: { type: 'upi' }, total_cycles: 12 });
});

it('retries an unpaid charge, but not one with an unknown result', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({
    ...base,
    'GET /v1/subscriptions/sub_1': { body: { ...SUB, status: 'unpaid' } },
    'GET /v1/subscriptions/sub_1/charges': page({ ...CHARGE, pay_url: 'https://pay.example/pay/abc' }, { ...CHARGE, id: 'sch_2', cycle: 2, failure_code: 'outcome_uncertain' }),
    'POST /v1/subscriptions/sub_1/charges/sch_1/retry': { body: { ...CHARGE, status: 'paid' } },
  });
  renderApp('/subscriptions/sub_1');
  expect(await screen.findByText(/billing stopped/)).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Pause' })).not.toBeInTheDocument();
  await waitFor(() => expect(screen.getAllByRole('button', { name: 'Void' })).toHaveLength(2));
  expect(screen.getAllByRole('button', { name: /Copy payment link/ })).toHaveLength(1);
  await user.click(screen.getByRole('button', { name: 'Retry' }));
  await user.click(await screen.findByRole('button', { name: 'Debit now' }));
  await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.url.pathname.endsWith('/charges/sch_1/retry'))).toBe(true));
});

it('cancels at the end of the period', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({
    ...base,
    'GET /v1/subscriptions/sub_1': { body: SUB },
    'POST /v1/subscriptions/sub_1/cancel': { body: { ...SUB, cancel_at_period_end: true } },
  });
  renderApp('/subscriptions/sub_1');
  await user.click(await screen.findByRole('button', { name: 'Cancel at period end' }));
  await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Cancel at period end' }));
  await waitFor(() => expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ at_period_end: true }));
});

it('changes the plan with proration after showing the price difference', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({
    ...base,
    'GET /v1/plans': page(PLAN, PLATINUM),
    'GET /v1/subscriptions/sub_1': { body: SUB },
    'GET /v1/mandates/mdt_1': { body: MANDATE },
    'GET /v1/subscriptions/sub_1/plan_change_preview': {
      body: { object: 'plan_change_preview', plan_id: 'plan_2', proration: LINES, proration_amount: 14565, next_payment_amount: 94565, currency: 'INR', next_billing_at: SUB.next_billing_at },
    },
    'PATCH /v1/subscriptions/sub_1': { body: { ...SUB, plan_id: 'plan_2', amount: 80000, pending_amount: 14565, pending_lines: LINES } },
  });
  renderApp('/subscriptions/sub_1');
  await user.click(await screen.findByRole('button', { name: 'Change plan' }));
  const dialog = await screen.findByRole('dialog');
  expect(await within(dialog).findByRole('option', { name: /Platinum/ })).toBeInTheDocument();
  expect(within(dialog).queryByRole('option', { name: /Gold/ })).not.toBeInTheDocument(); // the current plan
  expect(within(dialog).getByRole('radio', { name: /proration/ })).toBeChecked();
  expect(await within(dialog).findByText(LINES[1]!.description)).toBeInTheDocument();
  expect(within(dialog).getByText(/Next payment/)).toHaveTextContent('945.65');
  expect(calls.find((c) => c.url.pathname.endsWith('/plan_change_preview'))!.url.searchParams.get('plan_id')).toBe('plan_2');
  await user.click(within(dialog).getByRole('button', { name: 'Change plan' }));
  await waitFor(() => expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ plan_id: 'plan_2', proration: 'next_payment' }));
});

it('changes the plan from the next payment without a preview', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({
    ...base,
    'GET /v1/plans': page(PLAN, PLATINUM),
    'GET /v1/subscriptions/sub_1': { body: SUB },
    'GET /v1/mandates/mdt_1': { body: MANDATE },
    'PATCH /v1/subscriptions/sub_1': { body: { ...SUB, plan_id: 'plan_2', amount: 80000 } },
  });
  renderApp('/subscriptions/sub_1');
  await user.click(await screen.findByRole('button', { name: 'Change plan' }));
  const dialog = await screen.findByRole('dialog');
  await user.click(await within(dialog).findByRole('radio', { name: 'New price from the next payment' }));
  expect(within(dialog).getByText(/Next payment/)).toHaveTextContent('800.00');
  await user.click(within(dialog).getByRole('button', { name: 'Change plan' }));
  await waitFor(() => expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ plan_id: 'plan_2', proration: 'none' }));
});

it('offers no proration when the mandate debits a fixed amount', async () => {
  const user = userEvent.setup();
  mockFetch({ ...base, 'GET /v1/plans': page(PLAN, PLATINUM), 'GET /v1/subscriptions/sub_1': { body: SUB }, 'GET /v1/mandates/mdt_1': { body: { ...MANDATE, amount_rule: 'fixed' } } });
  renderApp('/subscriptions/sub_1');
  await user.click(await screen.findByRole('button', { name: 'Change plan' }));
  const dialog = await screen.findByRole('dialog');
  await waitFor(() => expect(within(dialog).getByRole('radio', { name: /proration/ })).toBeDisabled());
  expect(within(dialog).getByRole('radio', { name: 'New price from the next payment' })).toBeChecked();
});

it('moves to a yearly plan from the next billing date, without proration', async () => {
  const user = userEvent.setup();
  const YEARLY = { ...PLAN, id: 'plan_4', name: 'Gold yearly', amount: 499000, frequency: 'yearly' };
  const { calls } = mockFetch({
    ...base,
    'GET /v1/plans': page(PLAN, YEARLY),
    'GET /v1/subscriptions/sub_1': { body: SUB },
    'GET /v1/mandates/mdt_1': { body: { ...MANDATE, max_amount: 500000 } },
    'PATCH /v1/subscriptions/sub_1': { body: { ...SUB, plan_id: 'plan_4', amount: 499000, frequency: 'yearly' } },
  });
  renderApp('/subscriptions/sub_1');
  await user.click(await screen.findByRole('button', { name: 'Change plan' }));
  const dialog = await screen.findByRole('dialog');
  await user.selectOptions(await within(dialog).findByLabelText(/New plan/), 'plan_4');
  expect(within(dialog).getByRole('radio', { name: /proration/ })).toBeDisabled();
  expect(within(dialog).getByText(/billed yearly from the next billing date/)).toBeInTheDocument();
  await user.click(within(dialog).getByRole('button', { name: 'Change plan' }));
  await waitFor(() => expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ plan_id: 'plan_4', proration: 'none' }));
});

it('shows what waits for the next payment and the lines of a charge paid by credit', async () => {
  const user = userEvent.setup();
  const lines = [
    { description: 'Gold (8 Jan – 7 Feb 2027)', amount: 49900 },
    { description: 'Unused time on Platinum (9 Dec – 7 Jan 2027)', amount: -77143 },
    { description: 'Remaining time on Silver (9 Dec – 7 Jan 2027)', amount: 964 },
    { description: 'Credit carried to the next payment', amount: 26279 },
  ];
  mockFetch({
    ...base,
    'GET /v1/subscriptions/sub_1': { body: { ...SUB, pending_amount: 14565, pending_lines: LINES } },
    'GET /v1/subscriptions/sub_1/charges': page({ ...CHARGE, amount: 0, status: 'paid', payment_id: undefined, lines }),
  });
  renderApp('/subscriptions/sub_1');
  expect(await screen.findByRole('heading', { name: 'Added to the next payment' })).toBeInTheDocument();
  expect(screen.getByRole('table', { name: 'Waiting for the next payment' })).toHaveTextContent('145.65');
  expect(screen.getByText('Next payment').closest('div')).toHaveTextContent('644.65');
  expect(await screen.findByText('Paid by credit')).toBeInTheDocument();
  await user.click(screen.getByText(/4 lines/));
  expect(screen.getByRole('table', { name: 'Charge 1' })).toHaveTextContent('Credit carried to the next payment');
});

it('moves a subscription to a new mandate and shows the approval link until the customer approves', async () => {
  const user = userEvent.setup();
  const url = 'https://pay.example/checkout/mandate/mdt_2?token=t';
  const moving = { ...SUB, pending_mandate: { id: 'mdt_2', approve_by: '2026-12-15T05:00:00.000Z', checkout_url: url } };
  const { calls } = mockFetch({
    ...base,
    'GET /v1/subscriptions/sub_1': { body: SUB },
    'GET /v1/mandates/mdt_1': { body: MANDATE },
    'POST /v1/subscriptions/sub_1/mandate_change': { body: moving },
  });
  const { unmount } = renderApp('/subscriptions/sub_1');
  await user.click(await screen.findByRole('button', { name: 'Change mandate' }));
  const dialog = await screen.findByRole('dialog');
  await user.click(within(dialog).getByRole('button', { name: 'Change mandate' }));
  await waitFor(() => expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ method: { type: 'upi' } }));
  unmount();

  const after = mockFetch({
    ...base,
    'GET /v1/subscriptions/sub_1': { body: moving },
    'GET /v1/mandates/mdt_1': { body: MANDATE },
    'POST /v1/subscriptions/sub_1/mandate_change/cancel': { body: SUB },
  });
  renderApp('/subscriptions/sub_1');
  expect(await screen.findByText(url)).toBeInTheDocument();
  await user.click(screen.getByRole('button', { name: 'Keep the current mandate' }));
  await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Keep the current mandate' }));
  await waitFor(() => expect(after.calls.some((c) => c.method === 'POST' && c.url.pathname.endsWith('/mandate_change/cancel'))).toBe(true));
});

it('moves a subscription to a mandate the customer already gave', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({
    ...base,
    'GET /v1/subscriptions/sub_1': { body: SUB },
    'GET /v1/mandates/mdt_1': { body: MANDATE },
    'POST /v1/subscriptions/sub_1/mandate_change': { body: { ...SUB, mandate_id: 'mdt_3' } },
  });
  renderApp('/subscriptions/sub_1');
  await user.click(await screen.findByRole('button', { name: 'Change mandate' }));
  const dialog = await screen.findByRole('dialog');
  await user.selectOptions(within(dialog).getByLabelText(/New mandate/), 'existing');
  await user.type(within(dialog).getByLabelText(/Mandate ID/), 'mdt_3');
  await user.click(within(dialog).getByRole('button', { name: 'Change mandate' }));
  await waitFor(() => expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ mandate_id: 'mdt_3' }));
});

it('refunds the credit an ended subscription had left', async () => {
  const user = userEvent.setup();
  const ended = { ...SUB, status: 'cancelled', cancelled_at: at, next_billing_at: undefined, pending_amount: -24145, refundable_credit: 24145 };
  const { calls } = mockFetch({
    ...base,
    'GET /v1/subscriptions/sub_1': { body: ended },
    'POST /v1/subscriptions/sub_1/refund_credit': {
      body: { object: 'subscription_credit_refund', subscription_id: 'sub_1', amount: 24145, currency: 'INR', refunds: [], refundable_credit: 0 },
    },
  });
  renderApp('/subscriptions/sub_1');
  await user.click(await screen.findByRole('button', { name: 'Refund credit' }));
  expect(screen.getByText(/of credit left when the subscription ended/)).toHaveTextContent('241.45');
  await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: /^Refund .*241\.45$/ }));
  await waitFor(() => expect(calls.find((c) => c.method === 'POST')!.body).toEqual({}));
});

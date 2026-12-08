import { expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';

const at = '2026-12-08T05:00:00.000Z';
const PLAN = { id: 'plan_1', object: 'plan', name: 'Gold', description: '', amount: 49900, currency: 'INR', frequency: 'monthly', trial_days: 0, active: true, created_at: at };
const SUB = {
  id: 'sub_1', object: 'subscription', customer_id: 'cus_1', plan_id: 'plan_1', plan_name: 'Gold', mandate_id: 'mdt_1', status: 'active', amount: 49900, currency: 'INR',
  frequency: 'monthly', cycles: 1, cancel_at_period_end: false, next_billing_at: '2027-01-08T05:00:00.000Z', livemode: false, created_at: at,
};
const CHARGE = { id: 'sch_1', object: 'subscription_charge', cycle: 1, period_start: at, period_end: at, amount: 49900, currency: 'INR', status: 'unpaid', attempts: 4, payment_id: 'pay_1' };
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

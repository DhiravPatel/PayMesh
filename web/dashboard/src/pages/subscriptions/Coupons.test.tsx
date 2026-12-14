import { expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';

const at = '2026-12-08T05:00:00.000Z';
const COUPON = { id: 'cpn_1', object: 'coupon', code: 'WELCOME10', name: 'Welcome', percent_off: 1000, duration: 'repeating', duration_periods: 3, max_redemptions: 100, times_redeemed: 7, active: true, created_at: at };
const SUB = {
  id: 'sub_1', object: 'subscription', customer_id: 'cus_1', plan_id: 'plan_1', plan_name: 'Gold', mandate_id: 'mdt_1', status: 'active', amount: 49900, currency: 'INR',
  frequency: 'monthly', cycles: 1, cancel_at_period_end: false, next_billing_at: '2027-01-08T05:00:00.000Z', pending_amount: 0, pending_lines: [], livemode: false, created_at: at,
};
const MANDATE = { id: 'mdt_1', object: 'mandate', amount_rule: 'max', max_amount: 100000, currency: 'INR', status: 'active' };
const page = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/subscriptions/sub_1/charges': { body: EMPTY_LIST },
  'GET /v1/coupons': page(COUPON),
  'GET /v1/coupons/cpn_1': { body: COUPON },
  'GET /v1/mandates/mdt_1': { body: MANDATE },
};
const posted = (calls: { method: string; body: unknown }[], method = 'POST') => calls.find((c) => c.method === method)?.body;

it('creates a percentage coupon for a number of payments', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'GET /v1/coupons': { body: EMPTY_LIST }, 'POST /v1/coupons': { status: 201, body: COUPON } });
  renderApp('/subscriptions/coupons');
  await user.click(await screen.findByRole('button', { name: 'Create coupon' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText(/Name/), 'Welcome');
  await user.type(within(dialog).getByLabelText(/Code/), 'welcome10');
  await user.type(within(dialog).getByLabelText(/Percent off/), '12.5');
  await user.selectOptions(within(dialog).getByLabelText('Applies to'), 'repeating');
  const create = within(dialog).getByRole('button', { name: 'Create coupon' });
  expect(create).toBeDisabled(); // the number of payments is missing
  await user.type(within(dialog).getByLabelText(/Number of payments/), '3');
  await user.type(within(dialog).getByLabelText(/Most uses/), '100');
  await user.click(create);
  await waitFor(() =>
    expect(posted(calls)).toEqual({ name: 'Welcome', code: 'welcome10', percent_off: 1250, duration: 'repeating', duration_periods: 3, max_redemptions: 100, applies_to: ['subscriptions'] }),
  );
});

it('creates a fixed amount coupon and checks the code', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'GET /v1/coupons': { body: EMPTY_LIST }, 'POST /v1/coupons': { status: 201, body: COUPON } });
  renderApp('/subscriptions/coupons');
  await user.click(await screen.findByRole('button', { name: 'Create coupon' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText(/Name/), 'Fifty off');
  await user.type(within(dialog).getByLabelText(/Code/), 'a b');
  expect(within(dialog).getByText('3 to 40 letters, digits, - or _')).toBeInTheDocument();
  await user.clear(within(dialog).getByLabelText(/Code/));
  await user.click(within(dialog).getByRole('radio', { name: 'Fixed amount' }));
  await user.type(within(dialog).getByLabelText(/Amount off/), '50');
  await user.selectOptions(within(dialog).getByLabelText('Applies to'), 'forever');
  await user.click(within(dialog).getByRole('button', { name: 'Create coupon' }));
  await waitFor(() => expect(posted(calls)).toEqual({ name: 'Fifty off', amount_off: 5000, currency: 'INR', duration: 'forever', applies_to: ['subscriptions'] }));
});

it('creates a discount code for payment pages, which needs a code', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'GET /v1/coupons': { body: EMPTY_LIST }, 'POST /v1/coupons': { status: 201, body: COUPON } });
  renderApp('/subscriptions/coupons');
  await user.click(await screen.findByRole('button', { name: 'Create coupon' }));
  const dialog = within(await screen.findByRole('dialog'));
  const uses = within(dialog.getByRole('group', { name: 'Where it can be used' }));
  expect(uses.getByLabelText('Subscriptions')).toBeChecked();
  expect(uses.getByLabelText('Payment pages')).not.toBeChecked();
  expect(dialog.getByLabelText(/Code/)).not.toBeRequired();
  await user.type(dialog.getByLabelText(/Name/), 'Summer');
  await user.type(dialog.getByLabelText(/Percent off/), '10');
  const create = dialog.getByRole('button', { name: 'Create coupon' });
  expect(create).toBeEnabled();

  await user.click(uses.getByLabelText('Payment pages'));
  await user.click(uses.getByLabelText('Subscriptions'));
  expect(dialog.getByLabelText(/Code/)).toBeRequired();
  expect(dialog.getByLabelText(/Code/)).toHaveAccessibleDescription(/Needed for payment pages/);
  expect(dialog.getByLabelText('Applies to')).toHaveAccessibleDescription(/Subscriptions only/);
  expect(create).toBeDisabled(); // no code yet

  await user.click(uses.getByLabelText('Payment pages'));
  expect(dialog.getByRole('group', { name: 'Where it can be used' })).toHaveAccessibleDescription(/Choose at least one/);
  expect(create).toBeDisabled();
  await user.click(uses.getByLabelText('Payment pages'));

  await user.type(dialog.getByLabelText(/Code/), 'summer10');
  await user.click(create);
  await waitFor(() => expect(posted(calls)).toEqual({ name: 'Summer', code: 'summer10', percent_off: 1000, duration: 'once', applies_to: ['payment_pages'] }));
});

it('shows what the server refused at the field it is about', async () => {
  const user = userEvent.setup();
  const refuse = (param: string, message: string) => ({ status: 400, body: { error: { type: 'invalid_request_error', code: 'invalid_request', param, message } } });
  let answer = refuse('code', 'the code SUMMER10 is already in use');
  mockFetch({ ...base, 'GET /v1/coupons': { body: EMPTY_LIST }, 'POST /v1/coupons': () => answer });
  renderApp('/subscriptions/coupons');
  await user.click(await screen.findByRole('button', { name: 'Create coupon' }));
  const dialog = within(await screen.findByRole('dialog'));
  await user.type(dialog.getByLabelText(/Name/), 'Summer');
  await user.type(dialog.getByLabelText(/Code/), 'SUMMER10');
  await user.type(dialog.getByLabelText(/Percent off/), '10');
  await user.click(dialog.getByRole('button', { name: 'Create coupon' }));
  await waitFor(() => expect(dialog.getByLabelText(/Code/)).toHaveAccessibleDescription(/The code SUMMER10 is already in use/));
  expect(dialog.getAllByText(/already in use/)).toHaveLength(1);
  expect(dialog.getByRole('button', { name: 'Create coupon' })).toBeDisabled();

  answer = refuse('applies_to', 'applies_to may list subscriptions and payment_pages');
  await user.type(dialog.getByLabelText(/Code/), 'X');
  expect(dialog.getByLabelText(/Code/)).not.toHaveAttribute('aria-invalid');
  await user.click(dialog.getByRole('button', { name: 'Create coupon' }));
  await waitFor(() => expect(dialog.getByRole('group', { name: 'Where it can be used' })).toHaveAccessibleDescription(/Applies_to may list subscriptions/));
});

it('changes where a coupon can be used', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({
    ...base,
    'GET /v1/coupons': page(COUPON, { ...COUPON, id: 'cpn_2', code: undefined, name: 'Staff', applies_to: ['subscriptions'] }),
    'PATCH /v1/coupons/cpn_1': { body: { ...COUPON, applies_to: ['subscriptions', 'payment_pages'] } },
  });
  renderApp('/subscriptions/coupons');
  expect((await screen.findByText('WELCOME10')).closest('tr')).toHaveTextContent('Subscriptions');

  // Without a code it cannot be used on payment pages.
  await user.click(screen.getByRole('button', { name: 'Edit Staff' }));
  let dialog = within(await screen.findByRole('dialog'));
  await user.click(dialog.getByLabelText('Payment pages'));
  expect(dialog.getByRole('group', { name: 'Where it can be used' })).toHaveAccessibleDescription(/this coupon has none/);
  expect(dialog.getByRole('button', { name: 'Save changes' })).toBeDisabled();
  await user.click(dialog.getByRole('button', { name: 'Cancel' }));

  await user.click(screen.getByRole('button', { name: 'Edit Welcome' }));
  dialog = within(await screen.findByRole('dialog'));
  expect(dialog.getByLabelText(/Name/)).toHaveValue('Welcome');
  expect(dialog.getByLabelText('Payment pages')).not.toBeChecked();
  expect(dialog.getByRole('button', { name: 'Save changes' })).toBeDisabled(); // nothing changed
  await user.click(dialog.getByLabelText('Payment pages'));
  await user.click(dialog.getByRole('button', { name: 'Save changes' }));
  await waitFor(() => expect(posted(calls, 'PATCH')).toEqual({ applies_to: ['subscriptions', 'payment_pages'] }));
});

it('shows where coupons can be used', async () => {
  mockFetch({ ...base, 'GET /v1/coupons': page({ ...COUPON, applies_to: ['payment_pages'] }, { ...COUPON, id: 'cpn_2', code: 'BOTH', name: 'Both', applies_to: ['subscriptions', 'payment_pages'] }) });
  renderApp('/subscriptions/coupons');
  const pagesOnly = (await screen.findByText('WELCOME10')).closest('tr')!;
  expect(pagesOnly).toHaveTextContent('10% off each order');
  expect(pagesOnly).toHaveTextContent('Payment pages');
  expect(pagesOnly).not.toHaveTextContent('Subscriptions');
  const both = screen.getByText('BOTH').closest('tr')!;
  expect(both).toHaveTextContent('10% off 3 payments');
  expect(both).toHaveTextContent('Subscriptions, payment pages');
});

it('lists coupons by status and deactivates one', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'PATCH /v1/coupons/cpn_1': { body: { ...COUPON, active: false } } });
  renderApp('/subscriptions/coupons');
  const row = (await screen.findByText('WELCOME10')).closest('tr')!;
  expect(row).toHaveTextContent('10% off 3 payments');
  expect(row).toHaveTextContent('7 of 100');
  await user.selectOptions(screen.getByLabelText('Status'), 'true');
  await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/coupons' && c.url.searchParams.get('active') === 'true')).toBe(true));
  await user.click(await screen.findByRole('button', { name: 'Deactivate Welcome' }));
  await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Deactivate' }));
  await waitFor(() => expect(posted(calls, 'PATCH')).toEqual({ active: false }));
});

it('subscribes a customer with a coupon', async () => {
  const user = userEvent.setup();
  const plan = { id: 'plan_1', object: 'plan', name: 'Gold', description: '', amount: 49900, currency: 'INR', frequency: 'monthly', trial_days: 0, active: true, created_at: at };
  const { calls } = mockFetch({
    ...base,
    'GET /v1/subscriptions': { body: EMPTY_LIST },
    'GET /v1/plans': page(plan),
    'POST /v1/subscriptions': { status: 201, body: SUB },
    'GET /v1/subscriptions/sub_1': { body: SUB },
  });
  renderApp('/subscriptions');
  await user.click(await screen.findByRole('button', { name: 'Create subscription' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(await within(dialog).findByLabelText(/Customer ID/), 'cus_1');
  expect(await within(dialog).findByRole('option', { name: /Gold/ })).toBeInTheDocument();
  await user.type(within(dialog).getByLabelText(/Coupon/), ' WELCOME10 ');
  await user.click(within(dialog).getByRole('button', { name: 'Create subscription' }));
  await waitFor(() => expect(posted(calls)).toEqual({ customer_id: 'cus_1', plan_id: 'plan_1', method: { type: 'upi' }, coupon: 'WELCOME10' }));
});

it('shows the coupon of a subscription and removes it', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({
    ...base,
    'GET /v1/subscriptions/sub_1': { body: { ...SUB, coupon_id: 'cpn_1', coupon_periods_left: 2 } },
    'PATCH /v1/subscriptions/sub_1': { body: SUB },
  });
  renderApp('/subscriptions/sub_1');
  const section = (await screen.findByRole('heading', { name: 'Coupon' })).closest('section')!;
  await waitFor(() => expect(section).toHaveTextContent('10% off 3 payments'));
  expect(section).toHaveTextContent('The next 2 payments');
  expect(screen.getByText('Next payment').closest('div')).toHaveTextContent('449.10');
  await user.click(within(section).getByRole('button', { name: 'Remove coupon' }));
  await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Remove coupon' }));
  await waitFor(() => expect(posted(calls, 'PATCH')).toEqual({ coupon: null }));
});

it('applies a coupon, but not to a mandate for a fixed amount', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'GET /v1/subscriptions/sub_1': { body: SUB }, 'PATCH /v1/subscriptions/sub_1': { body: { ...SUB, coupon_id: 'cpn_1' } } });
  renderApp('/subscriptions/sub_1');
  await user.click(await screen.findByRole('button', { name: 'Apply coupon' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText(/Coupon/), 'WELCOME10');
  await user.click(within(dialog).getByRole('button', { name: 'Apply coupon' }));
  await waitFor(() => expect(posted(calls, 'PATCH')).toEqual({ coupon: 'WELCOME10' }));
});

it('refuses a coupon when the mandate debits a fixed amount', async () => {
  const user = userEvent.setup();
  mockFetch({ ...base, 'GET /v1/subscriptions/sub_1': { body: SUB }, 'GET /v1/mandates/mdt_1': { body: { ...MANDATE, amount_rule: 'fixed' } } });
  renderApp('/subscriptions/sub_1');
  await user.click(await screen.findByRole('button', { name: 'Apply coupon' }));
  const dialog = await screen.findByRole('dialog');
  expect(await within(dialog).findByText(/mandate debits a fixed amount/)).toBeInTheDocument();
  await user.type(within(dialog).getByLabelText(/Coupon/), 'WELCOME10');
  expect(within(dialog).getByRole('button', { name: 'Apply coupon' })).toBeDisabled();
});

it('shows the discount among the lines of a charge', async () => {
  const user = userEvent.setup();
  const lines = [
    { description: 'Gold (8 Dec – 7 Jan 2027)', amount: 49900 },
    { description: 'Discount: Welcome', amount: -4990 },
  ];
  mockFetch({
    ...base,
    'GET /v1/subscriptions/sub_1': { body: SUB },
    'GET /v1/subscriptions/sub_1/charges': page({ id: 'sch_1', object: 'subscription_charge', cycle: 1, period_start: at, period_end: at, amount: 44910, currency: 'INR', lines, status: 'paid', attempts: 1, payment_id: 'pay_1' }),
  });
  renderApp('/subscriptions/sub_1');
  await user.click(await screen.findByText(/2 lines/));
  const table = screen.getByRole('table', { name: 'Charge 1' });
  expect(table).toHaveTextContent('Discount: Welcome');
  expect(table).toHaveTextContent('-₹49.90');
  expect(table).toHaveTextContent('449.10');
});

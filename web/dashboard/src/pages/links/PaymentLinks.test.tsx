import { expect, it } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { MockRequest } from '../../test/utils';
import { isoToLocalInput } from '../../lib/format';
import { parseReminderDays, reminderSchedule } from './linkForm';

const at = '2026-12-08T05:00:00.000Z';
const LINK = {
  id: 'plink_1', object: 'payment_link', url: 'https://pay.example/l/abc', amount: 49900, currency: 'INR', description: 'Invoice 7', status: 'active',
  max_uses: 5, use_count: 1, emailed_at: null, expires_at: '2027-03-01T10:00:00.000Z', created_at: at, reference: 'INV-7',
  customer_notify: { email: 'a***@buyer.example' }, accept_partial: false, amount_paid: 49900, reminder_days: [3], remind_before_expiry: false,
  next_reminder_at: '2026-12-11T05:00:00.000Z', reminders_sent: 0,
};
const PARTIAL = {
  ...LINK, id: 'plink_2', description: 'Course fee', reference: 'FEE-2', max_uses: null, use_count: 2, accept_partial: true, min_partial_amount: 10000,
  amount_paid: 20000, amount_due: 29900, reminder_days: [3, 7], remind_before_expiry: true, reminders_sent: 1,
};
const page = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/payments': { body: EMPTY_LIST },
  'GET /v1/payment_links': page(LINK, PARTIAL),
  'GET /v1/payment_links/plink_1': { body: LINK },
  'GET /v1/payment_links/plink_2': { body: PARTIAL },
};
const sent = (calls: MockRequest[], method: string, path: string) => calls.find((c) => c.method === method && c.url.pathname === path)?.body;

it('parses reminder days and describes the schedule', () => {
  expect(parseReminderDays('')).toBeUndefined();
  expect(parseReminderDays(' 14, 3 7 ')).toEqual([3, 7, 14]);
  expect(parseReminderDays('1, 2, 3, 4')).toBe('At most 3 days');
  expect(parseReminderDays('0')).toMatch(/from 1 to 60/);
  expect(parseReminderDays('61')).toMatch(/from 1 to 60/);
  expect(parseReminderDays('3, 3')).toBe('Day 3 is listed twice');
  expect(reminderSchedule({ reminder_days: [3, 7], remind_before_expiry: true })).toBe('Days 3 and 7 after it was created, and a day before it expires');
  expect(reminderSchedule({ reminder_days: [], remind_before_expiry: true })).toBe('A day before it expires');
  expect(reminderSchedule({})).toBe('None');
});

it('creates a link paid in parts with a reference and reminders', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'GET /v1/payment_links': { body: EMPTY_LIST }, 'POST /v1/payment_links': { status: 201, body: PARTIAL } });
  renderApp('/payment-links');
  await user.click(await screen.findByRole('button', { name: 'Create link' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText(/^Amount/), '499');
  await user.type(within(dialog).getByLabelText(/^Reference/), 'FEE 2');
  expect(within(dialog).getByText(/without spaces/)).toBeInTheDocument();
  await user.clear(within(dialog).getByLabelText(/^Reference/));
  await user.type(within(dialog).getByLabelText(/^Reference/), 'FEE-2');
  // Reminders are e-mailed: without an address they are off.
  expect(within(dialog).getByLabelText(/Days after creation/)).toBeDisabled();
  expect(within(dialog).getByText(/Reminders go to live links only/)).toBeInTheDocument();
  await user.click(within(dialog).getByLabelText('Let the customer pay in parts'));
  expect(within(dialog).queryByLabelText(/Number of payments/)).not.toBeInTheDocument();
  await user.type(within(dialog).getByLabelText(/Smallest part/), '1000');
  expect(within(dialog).getByText('At most the amount of the link')).toBeInTheDocument();
  await user.clear(within(dialog).getByLabelText(/Smallest part/));
  await user.type(within(dialog).getByLabelText(/Smallest part/), '100');
  await user.type(within(dialog).getByLabelText(/Customer e-mail/), 'ann@buyer.example');
  await user.type(within(dialog).getByLabelText(/Days after creation/), '7, 3');
  const before = within(dialog).getByLabelText('A day before it expires');
  expect(before).toBeDisabled(); // no expiry yet
  fireEvent.change(within(dialog).getByLabelText(/^Expires/), { target: { value: '2027-03-01T15:30' } });
  await user.click(before);
  await user.click(within(dialog).getByRole('button', { name: 'Create payment link' }));
  await waitFor(() =>
    expect(sent(calls, 'POST', '/v1/payment_links')).toEqual({
      amount: 49900,
      currency: 'INR',
      reference: 'FEE-2',
      customer_notify: { email: 'ann@buyer.example' },
      accept_partial: true,
      min_partial_amount: 10000,
      expires_at: new Date('2027-03-01T15:30').toISOString(),
      reminder_days: [3, 7],
      remind_before_expiry: true,
    }),
  );
});

it('lists links with references, what is paid and due, and filters them', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch(base);
  renderApp('/payment-links');
  const row = (await screen.findByText('FEE-2')).closest('tr')!;
  expect(row).toHaveTextContent('Course fee');
  expect(row).toHaveTextContent(/200\.00 paid, .*299\.00 due/);
  expect(screen.getByText('INV-7').closest('tr')).not.toHaveTextContent(/ due/);
  await user.selectOptions(screen.getByLabelText('Status'), 'inactive');
  await user.type(screen.getByLabelText('Reference'), 'INV-7');
  await waitFor(() =>
    expect(
      calls.some((c) => c.url.pathname === '/v1/payment_links' && c.url.searchParams.get('status') === 'inactive' && c.url.searchParams.get('reference') === 'INV-7'),
    ).toBe(true),
  );
});

it('edits a link, sending null for the fields that were cleared', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'PATCH /v1/payment_links/plink_1': { body: { ...LINK, description: 'Invoice 7b' } } });
  renderApp('/payment-links/plink_1');
  await user.click(await screen.findByRole('button', { name: 'Edit' }));
  const dialog = await screen.findByRole('dialog', { name: 'Edit payment link' });
  expect(within(dialog).getByLabelText(/^Expires/)).toHaveValue(isoToLocalInput(LINK.expires_at));
  expect(within(dialog).getByLabelText(/Days after creation/)).toHaveValue('3');
  const description = within(dialog).getByLabelText(/^Description/);
  await user.clear(description);
  await user.type(description, 'Invoice 7b');
  await user.clear(within(dialog).getByLabelText(/^Reference/));
  fireEvent.change(within(dialog).getByLabelText(/^Expires/), { target: { value: '' } });
  const uses = within(dialog).getByLabelText(/Number of payments/);
  await user.clear(uses);
  await user.type(uses, '1');
  expect(within(dialog).getByText(/more than the 1 payment so far/)).toBeInTheDocument();
  await user.clear(uses);
  await user.clear(within(dialog).getByLabelText(/Days after creation/));
  await user.click(within(dialog).getByRole('button', { name: 'Save changes' }));
  await waitFor(() =>
    expect(sent(calls, 'PATCH', '/v1/payment_links/plink_1')).toEqual({
      description: 'Invoice 7b',
      reference: null,
      expires_at: null,
      max_uses: null,
      reminder_days: null,
    }),
  );
});

it('shows a link paid in parts with its reminders, and edits its smallest part and e-mail', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'PATCH /v1/payment_links/plink_2': { body: PARTIAL } });
  renderApp('/payment-links/plink_2');
  const details = await screen.findByRole('region', { name: 'Details' });
  expect(details).toHaveTextContent(/Amount paid.*200\.00/);
  expect(details).toHaveTextContent(/Amount due.*299\.00/);
  expect(details).toHaveTextContent(/at least .*100\.00 a part/);
  const reminders = screen.getByRole('region', { name: 'Reminders' });
  expect(reminders).toHaveTextContent('Days 3 and 7 after it was created, and a day before it expires');
  expect(within(reminders).getByText('Reminders sent').closest('.dl__row')).toHaveTextContent('Reminders sent1');
  expect(within(reminders).getByText('Next reminder').closest('.dl__row')).not.toHaveTextContent('None');
  expect(reminders).toHaveTextContent('Reminders go to live links only');
  await user.click(screen.getByRole('button', { name: 'Edit' }));
  const dialog = await screen.findByRole('dialog', { name: 'Edit payment link' });
  expect(within(dialog).queryByLabelText(/Number of payments/)).not.toBeInTheDocument();
  const smallest = within(dialog).getByLabelText(/Smallest part/);
  expect(smallest).toHaveValue('100.00');
  await user.clear(smallest);
  await user.type(within(dialog).getByLabelText(/New customer e-mail/), 'bea@buyer.example');
  await user.click(within(dialog).getByRole('button', { name: 'Save changes' }));
  await waitFor(() => expect(sent(calls, 'PATCH', '/v1/payment_links/plink_2')).toEqual({ min_partial_amount: null, customer_notify: { email: 'bea@buyer.example' } }));
});

it('removes the customer e-mail, which stops the reminders', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'PATCH /v1/payment_links/plink_2': { body: PARTIAL } });
  renderApp('/payment-links/plink_2');
  await user.click(await screen.findByRole('button', { name: 'Edit' }));
  const dialog = await screen.findByRole('dialog', { name: 'Edit payment link' });
  await user.click(within(dialog).getByLabelText('Remove the customer e-mail'));
  expect(within(dialog).getByLabelText(/Days after creation/)).toBeDisabled();
  expect(within(dialog).getByLabelText('A day before it expires')).not.toBeChecked();
  await user.click(within(dialog).getByRole('button', { name: 'Save changes' }));
  await waitFor(() =>
    expect(sent(calls, 'PATCH', '/v1/payment_links/plink_2')).toEqual({ customer_notify: null, reminder_days: null, remind_before_expiry: false }),
  );
});

it('activates an inactive link, and offers no changes to a completed one', async () => {
  const user = userEvent.setup();
  const inactive = { ...LINK, status: 'inactive' };
  const { calls } = mockFetch({
    ...base,
    'GET /v1/payment_links/plink_1': { body: inactive },
    'POST /v1/payment_links/plink_1/activate': { body: { ...LINK, status: 'active' } },
    'GET /v1/payment_links/plink_3': { body: { ...PARTIAL, id: 'plink_3', status: 'completed', amount_paid: 49900, amount_due: 0 } },
  });
  const view = renderApp('/payment-links/plink_1');
  expect(await screen.findByRole('button', { name: 'Edit' })).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Deactivate' })).not.toBeInTheDocument();
  await user.click(screen.getByRole('button', { name: 'Activate' }));
  await waitFor(() => expect(sent(calls, 'POST', '/v1/payment_links/plink_1/activate')).toEqual({}));
  view.unmount();

  renderApp('/payment-links/plink_3');
  expect(await screen.findByText('Amount due')).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Activate' })).not.toBeInTheDocument();
});

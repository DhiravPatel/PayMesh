import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { focusManager } from '@tanstack/react-query';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { Handler, MockRequest } from '../../test/utils';
import type * as CsvModule from '../../lib/csv';
import { dayStart } from '../../lib/format';
import { MAX_ROWS, bytesOf, readSheet, totals } from './rows';
import type { BatchType } from '../../api/types';

const saved: { name: string; text: string }[] = [];
vi.mock('../../lib/csv', async (original) => {
  const csv = await original<typeof CsvModule>();
  return { ...csv, downloadCsv: (name: string, rows: Parameters<typeof csv.toCsv>[0]) => saved.push({ name, text: csv.toCsv(rows) }) };
});

const at = '2026-12-08T05:00:00.000Z';
const TENANT = { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' };
const BATCH = { id: 'bat_1', object: 'batch', type: 'payment_links', name: 'Invoices', status: 'running', total: 3, pending: 2, created: 1, failed: 0, skipped: 0, livemode: false, created_at: at, completed_at: null };
const ROWS = [
  { id: 'batr_1', object: 'batch_row', row_number: 1, status: 'created', object_id: 'plink_1', url: 'https://pay.example/pay/abc', amount: 49900, currency: 'INR', reference: 'INV-1' },
  { id: 'batr_2', object: 'batch_row', row_number: 2, status: 'failed', amount: 1000, currency: 'JPY', reference: '=cmd', error: { code: 'invalid_request', message: 'reference is taken' } },
];
const list = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const base: Record<string, Handler> = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: TENANT },
  'GET /v1/batches/bat_1': { body: BATCH },
  'GET /v1/batches/bat_1/rows': list(...ROWS),
};
const live = () => window.sessionStorage.setItem('paymesh_place', JSON.stringify({ account: 'ten_A', mode: 'live' }));
const sent = (calls: MockRequest[], method: string, path: string) => calls.find((c) => c.method === method && c.url.pathname === path)?.body;
const paste = async (text: string) => fireEvent.change(await screen.findByLabelText('Or paste rows'), { target: { value: text } });

afterEach(() => {
  saved.length = 0;
  focusManager.setFocused(undefined);
});

describe('readSheet', () => {
  const ctx = { currency: 'INR', now: Date.parse('2026-12-11T00:00:00Z'), endOfDay: (d: string) => dayStart(d, 'Asia/Kolkata', 1) };
  const read = (type: BatchType, text: string, more = {}) => readSheet(type, text, { ...ctx, ...more });

  it('reads payment links: major units, the account currency, the end of a day', () => {
    const { rows } = read(
      'payment_links',
      ' Amount ,CURRENCY,description,reference,email,phone,expires_on,max_uses\n"1,234.50",,"Fee, term 1",INV-1,ann@x.example,+91 98765 43210,2027-03-31,2\n500,jpy,,,,,,\n',
    );
    expect(rows.map((r) => r.problems)).toEqual([[], []]);
    expect(rows.map((r) => r.body)).toEqual([
      {
        amount: 123450,
        currency: 'INR',
        description: 'Fee, term 1',
        reference: 'INV-1',
        customer_notify: { email: 'ann@x.example', phone: '+91 98765 43210' },
        expires_at: '2027-03-31T18:30:00.000Z', // midnight in India
        max_uses: 2,
      },
      { amount: 500, currency: 'JPY' },
    ]);
    expect(totals(rows)).toEqual([{ currency: 'INR', amount: 123450n }, { currency: 'JPY', amount: 500n }]);
  });

  it('finds the problems of each row of payment links', () => {
    const { rows } = read(
      'payment_links',
      'amount,currency,reference,email,phone,expires_on,max_uses\n' +
        ['12.345,INR,,,,,', '"12,50",,,,,,', ',INR,,,,,', '10,Rupee,,,,,', '10,,two words,,,,', '10,,A,nobody,,,', '10,,A,,12,,', '10,,,,9.19E+11,,', '10,,,,,2027-02-31,', '10,,,,,31/03/2027,', '10,,,,,2026-12-01,', '10,,,,,2030-01-01,', '10,,,,,,0', '10,,,,,,,x'].join('\n'),
    );
    const all = rows.map((r) => r.problems.join(' '));
    for (const [i, want] of [/Enter an amount in INR/, /Enter an amount/, /amount is missing/, /three letters/, /without spaces/, /not valid/, /reference A is also in row 6/, /country code/, /year-month-day/, /year-month-day/, /in the past/, /at most a year/, /max_uses/, /More cells/].entries()) expect(all[i]).toMatch(want);
    expect(all[6]).toMatch(/country code/);
    expect(rows.every((r) => !r.body)).toBe(true);
  });

  it('refuses a file it does not understand', () => {
    expect(read('payment_links', 'amount,colour,\n1,red,').error).toMatch(/^Unknown column: “colour”\. .*max_uses\.$/);
    expect(read('payment_links', '499,INR\n').error).toMatch(/Unknown columns: “499”, “inr”/);
    expect(read('payment_links', 'currency\nINR').error).toMatch(/“amount” is missing/);
    expect(read('payment_links', 'amount,Amount\n1,2').error).toMatch(/there twice/);
    expect(read('refunds', 'amount\n1').error).toMatch(/“payment_id” or “order_id” is missing/);
    expect(read('payment_links', 'amount\n"1').error).toMatch(/not closed/);
    expect(read('payment_links', 'PK\u0003��').error).toMatch(/not a CSV file in UTF-8/);
  });

  it('reads a refund in the currency of its payment', () => {
    const text = 'payment_id,order_id,amount,reason,refund_reference\npay_1,,500,Order cancelled,R1\npay_2,,500,,\n,ORD-3,,,';
    const before = read('refunds', text);
    expect(before.rows.map((r) => [r.lookup, r.body])).toEqual([['id:pay_1', undefined], ['id:pay_2', undefined], [undefined, { order_id: 'ORD-3' }]]);
    const payment = (key: string) => ({ currency: key === 'id:pay_1' ? 'INR' : 'JPY' });
    expect(read('refunds', text, { payment }).rows.map((r) => r.body)).toEqual([
      { payment_id: 'pay_1', amount: 50000, currency: 'INR', reason: 'order_cancelled', refund_reference: 'R1' },
      { payment_id: 'pay_2', amount: 500, currency: 'JPY' },
      { order_id: 'ORD-3' },
    ]);
  });

  it('reads whether a refund takes the transfers back', () => {
    const { rows } = read('refunds', 'payment_id,reverse_transfers\npay_1,yes\npay_2,FALSE\npay_3,\npay_4,perhaps');
    expect(rows.map((r) => r.body)).toEqual([{ payment_id: 'pay_1', reverse_transfers: true }, { payment_id: 'pay_2' }, { payment_id: 'pay_3' }, undefined]);
    expect(rows[3]!.problems).toEqual(['Write yes or no in reverse_transfers, or leave it empty.']);
  });

  it('finds the problems of each row of refunds', () => {
    const { rows } = read('refunds', 'payment_id,order_id,amount,reason,refund_reference\n,,,,\n,,1,,\npay_1,O1,,,\nxyz,,,,\npay_1,,,angry,\npay_2,,,,R\npay_3,,,,R\npay_4,,,,\npay_4,,5,,', {
      payment: () => ({ currency: 'INR' }),
    });
    expect(rows.map((r) => r.problems.join(' '))).toEqual([
      'Give a payment_id or an order_id.',
      'Give either payment_id or order_id, not both.',
      'A payment ID starts with pay_.',
      expect.stringMatching(/^The reason can be: requested_by_customer/),
      '',
      'The refund_reference R is also in row 5.',
      '',
      'This payment is also in row 7, and one of the two rows refunds all of it.',
    ]);
  });
});

describe('creating a batch', () => {
  it('shows a problem on its row, then creates the links with amounts in minor units', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/batches': { status: 201, body: BATCH } });
    renderApp('/batches/new?type=payment_links');
    await paste('amount,reference,email\n499,INV-1,\nfree,INV-2,ann@x.example');
    const preview = await screen.findByRole('region', { name: 'Preview' });
    await within(preview).findByText(/1 with a problem/);
    const bad = within(preview).getByText('INV-2').closest('tr')!;
    expect(bad).toHaveTextContent('Enter an amount in INR, such as 12.50.');
    expect(within(preview).getByText('INV-1').closest('tr')).toHaveTextContent('None');
    expect(within(preview).getByRole('button', { name: 'Create 2 payment links' })).toBeDisabled();
    await user.click(within(preview).getByLabelText('Show only the rows with a problem'));
    expect(within(preview).queryByText('INV-1')).not.toBeInTheDocument();

    await paste('amount,reference,email\n499,INV-1,\n1.5,INV-2,ann@x.example');
    expect(await within(preview).findByText(/No problems found/)).toHaveTextContent(/2 rows.*Total: .*500\.50/);
    expect(within(preview).getByText('Test links are not e-mailed.')).toBeInTheDocument();
    await user.type(screen.getByLabelText('Name (optional)'), 'March');
    await user.click(within(preview).getByRole('button', { name: 'Create 2 payment links' }));
    await waitFor(() =>
      expect(sent(calls, 'POST', '/v1/batches')).toEqual({
        type: 'payment_links',
        name: 'March',
        rows: [
          { amount: 49900, currency: 'INR', reference: 'INV-1' },
          { amount: 150, currency: 'INR', reference: 'INV-2', customer_notify: { email: 'ann@x.example' } },
        ],
      }),
    );
    expect(await screen.findByRole('heading', { level: 1, name: /Invoices/ })).toBeInTheDocument();
  });

  it('reads a chosen or dropped file and names the batch after it', async () => {
    const user = userEvent.setup();
    mockFetch(base);
    renderApp('/batches/new');
    const input = await screen.findByLabelText('CSV file');
    await user.upload(input, new File(['﻿Amount;Reference\r\n"1,000";A\r\n'], 'march.csv', { type: 'text/csv' }));
    expect(await screen.findByRole('button', { name: 'Create 1 payment link' })).toBeEnabled();
    expect(screen.getByLabelText('Name (optional)')).toHaveValue('march');
    fireEvent.drop(input.closest('.dropzone')!, { dataTransfer: { files: [new File(['amount,colour\n1,red'], 'x.csv')] } });
    expect(await screen.findByRole('alert')).toHaveTextContent('Unknown column: “colour”');
    await user.click(screen.getByRole('button', { name: 'Download CSV template' }));
    expect(saved).toEqual([{ name: 'paymesh-payment-links.csv', text: 'amount,currency,description,reference,email,phone,expires_on,max_uses\r\n' }]);
  });

  it('puts the problems that the server found on their rows', async () => {
    const user = userEvent.setup();
    const error = {
      type: 'invalid_request_error', code: 'invalid_request', param: 'rows[1].currency', message: 'row 2: currency USD is not enabled for this account',
      details: { invalid_rows: 1, rows: [{ row: 2, param: 'currency', message: 'currency USD is not enabled for this account' }] },
    };
    const { calls } = mockFetch({ ...base, 'POST /v1/batches': { status: 400, body: { error } } });
    renderApp('/batches/new?type=payment_links');
    await paste('amount,currency,reference\n1,INR,A\n2,USD,B');
    await user.click(await screen.findByRole('button', { name: 'Create 2 payment links' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('No links were created. 1 row has a problem, marked above.');
    expect(screen.getByText('B').closest('tr')).toHaveTextContent('Currency USD is not enabled for this account');
    expect(screen.getByText('A').closest('tr')).toHaveTextContent('None');
    expect(screen.getByRole('button', { name: 'Create 2 payment links' })).toBeDisabled();
    // A correction is a new try.
    await paste('amount,currency,reference\n1,INR,A\n2,INR,B');
    await waitFor(() => expect(screen.getByRole('button', { name: 'Create 2 payment links' })).toBeEnabled());
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(calls.filter((c) => c.method === 'POST')).toHaveLength(1);
  });

  it('refunds in live mode only after a warning and a confirmation, in the currency of each payment', async () => {
    live();
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/payments/pay_1': { body: { id: 'pay_1', currency: 'JPY' } },
      'GET /v1/payments': list({ id: 'pay_9', currency: 'INR' }),
      'POST /v1/batches': { status: 201, body: { ...BATCH, type: 'refunds' } },
    });
    renderApp('/batches/new?type=refunds');
    await paste('payment_id,order_id,amount,refund_reference,reverse_transfers\npay_1,,500,R1,\n,ORD-9,2.50,,\npay_3,,,R3,TRUE');
    const preview = await screen.findByRole('region', { name: 'Preview' });
    await within(preview).findByText(/No problems found/);
    expect(preview).toHaveTextContent(/1 row refunds everything that is left of the payment\. The others refund .*500 and .*2\.50 in all/);
    expect(preview).toHaveTextContent('1 row that refunds a part has no refund_reference');
    expect(preview).toHaveTextContent('This is live mode. Money will be returned to your customers.');
    expect(calls.find((c) => c.url.pathname === '/v1/payments')?.url.searchParams.get('order_id')).toBe('ORD-9');
    await user.click(within(preview).getByRole('button', { name: 'Refund 3 payments' }));
    const dialog = await screen.findByRole('dialog', { name: 'Confirm the refunds' });
    expect(dialog).toHaveTextContent('everything that is left of 1 other payment');
    expect(dialog).toHaveTextContent('In 1 row the recipients of the split payment give their share back.');
    expect(calls.some((c) => c.method === 'POST')).toBe(false);
    await user.click(within(dialog).getByRole('button', { name: 'Refund 3 payments' }));
    await waitFor(() =>
      expect(sent(calls, 'POST', '/v1/batches')).toEqual({
        type: 'refunds',
        rows: [{ payment_id: 'pay_1', amount: 500, currency: 'JPY', refund_reference: 'R1' }, { order_id: 'ORD-9', amount: 250, currency: 'INR' }, { payment_id: 'pay_3', refund_reference: 'R3', reverse_transfers: true }],
      }),
    );
  });

  it('shows a payment that does not exist on its row', async () => {
    mockFetch({ ...base, 'GET /v1/payments/pay_404': { status: 404, body: { error: { code: 'resource_missing', message: 'x' } } }, 'GET /v1/payments': { body: EMPTY_LIST } });
    renderApp('/batches/new?type=refunds');
    await paste('payment_id,order_id,amount\npay_404,,5\n,O1,5');
    expect((await screen.findByText('No payment has this ID.')).closest('tr')).toHaveTextContent('pay_404');
    expect(screen.getByText('No paid payment has this order_id.').closest('tr')).toHaveTextContent('O1');
    expect(screen.getByRole('button', { name: 'Refund 2 payments' })).toBeDisabled();
  });

  it('asks for the password again and then sends the same request', async () => {
    const user = userEvent.setup();
    let tries = 0;
    const { calls } = mockFetch({
      ...base,
      'POST /v1/batches': () => (++tries === 1 ? { status: 403, body: { error: { type: 'permission_error', code: 'reauthentication_required', message: 'confirm your password' } } } : { status: 201, body: BATCH }),
      'POST /v1/auth/reauth': { body: {} },
    });
    renderApp('/batches/new?type=refunds');
    await paste('payment_id\npay_1');
    await user.click(await screen.findByRole('button', { name: 'Refund 1 payment' }));
    await user.click(within(await screen.findByRole('dialog', { name: 'Confirm the refunds' })).getByRole('button', { name: 'Refund 1 payment' }));
    const again = await screen.findByRole('dialog', { name: "Confirm it's you" });
    await user.type(within(again).getByLabelText(/^Password/), 'secret');
    await user.click(within(again).getByRole('button', { name: 'Confirm and continue' }));
    expect(await screen.findByRole('heading', { level: 1, name: /Invoices/ })).toBeInTheDocument();
    const posts = calls.filter((c) => c.method === 'POST' && c.url.pathname === '/v1/batches');
    expect(posts).toHaveLength(2);
    expect(posts[1]!.headers.get('Idempotency-Key')).toBe(posts[0]!.headers.get('Idempotency-Key'));
  });

  it('does not split a file that is too long', async () => {
    const { calls } = mockFetch(base);
    renderApp('/batches/new?type=payment_links');
    await paste(`amount\n${'1\n'.repeat(MAX_ROWS + 1)}`);
    expect(await screen.findByText(/This file has 1,001 rows; a batch takes at most 1,000\. Split it into 2 files/)).toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Preview' })).not.toBeInTheDocument();
    // Under 1,000 rows, but too many bytes. The size is that of the UTF-8 text.
    await paste(`amount,description\n${`1,${'é'.repeat(200)}\n`.repeat(700)}`);
    expect(await screen.findByText(/too large for one batch/, undefined, { timeout: 5000 })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create 700 payment links' })).toBeDisabled();
    expect(calls.some((c) => c.method === 'POST')).toBe(false);
    expect(bytesOf({ type: 'refunds', rows: [{ order_id: 'é' }] })).toBe(JSON.stringify({ type: 'refunds', rows: [{ order_id: 'é' }] }).length + 1);
  });

  it('needs the permission of what the batch makes', async () => {
    const session = { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme', role: 'support' }] };
    mockFetch({ ...base, 'GET /v1/auth/session': { body: session }, 'GET /v1/refunds': { body: EMPTY_LIST }, 'GET /v1/payment_links': { body: EMPTY_LIST } });
    const view = renderApp('/payment-links');
    await screen.findByRole('heading', { level: 1, name: 'Payment links' });
    expect(within(screen.getByRole('main')).getByRole('link', { name: 'Batches' })).toHaveAttribute('href', '/batches?type=payment_links');
    expect(screen.queryByRole('link', { name: 'Bulk create' })).not.toBeInTheDocument();
    view.unmount();
    const refunds = renderApp('/refunds');
    expect(await screen.findByRole('link', { name: 'Bulk refund' })).toHaveAttribute('href', '/batches/new?type=refunds');
    refunds.unmount();
    renderApp('/batches/new?type=payment_links');
    expect(await screen.findByText('Your role cannot create payment links in this mode.')).toBeInTheDocument();
  });
});

describe('a batch', () => {
  it('lists batches', async () => {
    mockFetch({ ...base, 'GET /v1/batches': list({ ...BATCH, status: 'completed', created: 2, failed: 1, pending: 0 }) });
    renderApp('/batches');
    const row = (await screen.findByRole('cell', { name: 'Invoices' })).closest('tr')!;
    expect(row).toHaveTextContent('Payment links');
    expect(row).toHaveTextContent('2 of 3 created, 1 failed');
  });

  it('follows a batch until it has ended', async () => {
    let gets = 0;
    const done = { ...BATCH, status: 'completed', pending: 0, created: 2, failed: 1, completed_at: at };
    const { calls } = mockFetch({ ...base, 'GET /v1/batches/bat_1': () => ({ body: ++gets < 3 ? BATCH : done }) });
    renderApp('/batches/bat_1');
    const bar = await screen.findByRole('progressbar');
    expect(bar).toHaveAttribute('aria-valuenow', '1');
    expect(bar).toHaveAttribute('aria-valuemax', '3');
    expect(screen.getByText('1 of 3 rows done')).toBeInTheDocument();
    expect(await screen.findByRole('link', { name: 'plink_1' })).toHaveAttribute('href', '/payment-links/plink_1');
    expect(await screen.findByText('3 of 3 rows done', undefined, { timeout: 7000 })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Cancel batch' })).not.toBeInTheDocument();
    const before = gets;
    const rowsRead = calls.filter((c) => c.url.pathname.endsWith('/rows')).length;
    await new Promise((r) => setTimeout(r, 2500));
    expect(gets).toBe(before);
    expect(calls.filter((c) => c.url.pathname.endsWith('/rows')).length).toBeLessThanOrEqual(rowsRead + 1); // the last rows
  }, 15_000);

  it('does not ask while the tab is hidden', async () => {
    let gets = 0;
    mockFetch({ ...base, 'GET /v1/batches/bat_1': () => ({ body: (gets++, BATCH) }) });
    renderApp('/batches/bat_1');
    await screen.findByRole('progressbar');
    focusManager.setFocused(false);
    const before = gets;
    await new Promise((r) => setTimeout(r, 2500));
    expect(gets).toBe(before);
  }, 10_000);

  it('says why a batch waits, and why PayMesh stopped one', async () => {
    mockFetch({ ...base, 'GET /v1/batches/bat_1': { body: { ...BATCH, wait_until: '2026-12-08T06:00:00.000Z', wait_reason: 'too many e-mails in an hour' } } });
    const view = renderApp('/batches/bat_1');
    expect(await screen.findByText(/Waiting until/)).toBeInTheDocument();
    expect(screen.getByText(/Too many e-mails in an hour/)).toBeInTheDocument();
    view.unmount();
    mockFetch({ ...base, 'GET /v1/batches/bat_1': { body: { ...BATCH, status: 'cancelled', pending: 0, skipped: 2, error: 'the API key was revoked' } } });
    renderApp('/batches/bat_1');
    expect(await screen.findByText(/The API key was revoked/)).toBeInTheDocument();
  });

  it('cancels after a confirmation', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/batches/bat_1/cancel': { body: { ...BATCH, status: 'cancelled', pending: 0, skipped: 2 } } });
    renderApp('/batches/bat_1');
    await user.click(await screen.findByRole('button', { name: 'Cancel batch' }));
    const dialog = await screen.findByRole('dialog', { name: 'Cancel batch' });
    expect(dialog).toHaveTextContent('Payment links that were made stay.');
    await user.click(within(dialog).getByRole('button', { name: 'Stop the batch' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/batches/bat_1/cancel')).toEqual({}));
  });

  it('filters its rows and saves them all as a file that is safe to open', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'GET /v1/batches/bat_1': { body: { ...BATCH, status: 'completed', pending: 0 } } });
    renderApp('/batches/bat_1');
    const region = await screen.findByRole('region', { name: 'Rows' });
    expect((await within(region).findByText('Reference is taken')).closest('tr')).toHaveTextContent('Failed');
    await user.selectOptions(within(region).getByLabelText('Status'), 'failed');
    await waitFor(() => expect(calls.some((c) => c.url.pathname.endsWith('/rows') && c.url.searchParams.get('status') === 'failed')).toBe(true));
    await user.click(within(region).getByRole('button', { name: 'Download results CSV' }));
    await waitFor(() => expect(saved).toHaveLength(1));
    expect(saved[0]!.text).toBe(
      'row,status,id,url,reference,payment_id,order_id,amount,currency,error,amount_minor\r\n' +
        '1,created,plink_1,https://pay.example/pay/abc,INV-1,,,499.00,INR,,49900\r\n' +
        "2,failed,,,'=cmd,,,1000,JPY,reference is taken,1000\r\n",
    );
    expect(calls[calls.length - 1]!.url.searchParams.get('status')).toBeNull(); // every row
  });

  it('shows a refund in the currency of its payment when the request did not say it, never in the account’s', async () => {
    const user = userEvent.setup();
    const refundRows = [
      // Made through the API without `currency`: 500 is ¥500 of a payment in yen, not ₹5.00.
      { id: 'batr_1', object: 'batch_row', row_number: 1, status: 'created', object_id: 're_1', amount: 500, payment_id: 'pay_1', reference: 'R1' },
      { id: 'batr_2', object: 'batch_row', row_number: 2, status: 'failed', amount: 2500, order_id: 'ORD-404', error: { code: 'resource_missing', message: 'no paid payment' } },
      { id: 'batr_3', object: 'batch_row', row_number: 3, status: 'created', object_id: 're_3', amount: 25000, currency: 'INR', payment_id: 'pay_3' },
    ];
    mockFetch({
      ...base,
      'GET /v1/batches/bat_1': { body: { ...BATCH, type: 'refunds', status: 'completed', total: 3, pending: 0, created: 2, failed: 1 } },
      'GET /v1/batches/bat_1/rows': list(...refundRows),
      'GET /v1/payments/pay_1': { body: { id: 'pay_1', object: 'payment', currency: 'JPY' } },
      'GET /v1/payments': list(),
    });
    renderApp('/batches/bat_1');
    const region = await screen.findByRole('region', { name: 'Rows' });
    const row = (n: string) => within(region).getByRole('cell', { name: n }).closest('tr')!;
    await waitFor(() => expect(row('1')).toHaveTextContent('¥500'));
    expect(row('1')).not.toHaveTextContent('₹');
    // The payment of the order is not known: the amount is not put in any currency.
    await waitFor(() => expect(row('2')).toHaveTextContent('2,500 in minor units'));
    expect(row('2')).not.toHaveTextContent('₹');
    expect(row('3')).toHaveTextContent('₹250.00');
    await user.click(within(region).getByRole('button', { name: 'Download results CSV' }));
    await waitFor(() => expect(saved).toHaveLength(1));
    expect(saved[0]!.text).toBe(
      'row,status,id,url,reference,payment_id,order_id,amount,currency,error,amount_minor\r\n' +
        '1,created,re_1,,R1,pay_1,,500,JPY,,500\r\n' +
        '2,failed,,,,,ORD-404,,,no paid payment,2500\r\n' +
        '3,created,re_3,,,pay_3,,250.00,INR,,25000\r\n',
    );
  });
});

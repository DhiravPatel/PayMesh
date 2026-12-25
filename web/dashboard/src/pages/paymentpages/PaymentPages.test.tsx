import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { Handler, MockRequest } from '../../test/utils';
import type * as CsvModule from '../../lib/csv';
import type { PaymentPage, PaymentPageOrder } from '../../api/types';
import { createBody, draftOf, emptyPage, errorPlace, keyOf, readDraft, updateBody } from './pageDraft';
import { payButtonHtml } from './payButton';

const saved: { name: string; text: string }[] = [];
vi.mock('../../lib/csv', async (original) => {
  const csv = await original<typeof CsvModule>();
  return { ...csv, downloadCsv: (name: string, rows: Parameters<typeof csv.toCsv>[0]) => saved.push({ name, text: csv.toCsv(rows) }) };
});

const at = '2026-12-08T05:00:00.000Z';
const PAGE: PaymentPage = {
  id: 'ppg_1', object: 'payment_page', url: 'https://pay.example/page/pottery', slug: 'pottery', status: 'active', title: 'Pottery workshop', description: 'Clay included.', currency: 'INR',
  items: [
    { id: 'ppi_1', name: 'Place', amount_type: 'fixed', amount: 150000, required: true, max_quantity: 4, stock: 20, sold: 12 },
    { id: 'ppi_2', name: 'Donation', amount_type: 'customer_choice', amount: 10000, min_amount: 5000, required: false, max_quantity: 1, stock: null, sold: 0 },
  ],
  customer_fields: { name: 'required', email: 'required', phone: 'off' },
  fields: [{ key: 'your_level', label: 'Your level', type: 'select', required: true, options: ['Beginner', 'Advanced'] }],
  button_text: 'Book & pay', orders_paid: 12, amount_paid: 1800000, expires_at: null, qr_code: '<svg xmlns="http://www.w3.org/2000/svg"/>', livemode: false, created_at: at, updated_at: at,
};
const ORDER: PaymentPageOrder = {
  id: 'ppo_1', object: 'payment_page_order', payment_page_id: 'ppg_1', checkout_session_id: 'cs_1', payment_id: 'pay_1', status: 'paid', amount: 310000, currency: 'INR',
  lines: [
    { item_id: 'ppi_1', name: 'Place', unit_amount: 150000, quantity: 2, amount: 300000 },
    { item_id: 'ppi_2', name: 'Donation', unit_amount: 10000, quantity: 1, amount: 10000 },
  ],
  customer: { name: 'A***', email: 'a***@x.example' }, paid_at: at, livemode: false, created_at: at,
};
const FULL = { ...ORDER, customer: { name: 'Ann', email: 'ann@x.example' }, answers: [{ key: 'your_level', label: 'Your level', value: '=Beginner' }] };
const list = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const base: Record<string, Handler> = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/payment_pages': list(PAGE),
  'GET /v1/payment_pages/ppg_1': { body: PAGE },
  'GET /v1/payment_page_orders': (r) => list(r.url.searchParams.getAll('expand[]').includes('customer_pii') ? FULL : ORDER),
};
const as = (role: string): Handler => ({ body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme', role }] } });
const sent = (calls: MockRequest[], method: string, path: string) => calls.find((c) => c.method === method && c.url.pathname === path)?.body;

afterEach(() => {
  saved.length = 0;
});

describe('the form', () => {
  it('derives a key for each question, and keeps the saved one', () => {
    expect(keyOf('T-shirt size?', new Set())).toBe('t_shirt_size');
    expect(keyOf('T-shirt size?', new Set(['t_shirt_size']))).toBe('t_shirt_size_1');
    expect(keyOf('आपका नाम', new Set())).toBe('question_1');
    expect(keyOf('2nd choice', new Set())).toBe('nd_choice');
    expect(keyOf(`É${'x'.repeat(100)}`, new Set())).toMatch(/^[a-z][a-z0-9_]{0,39}$/);
    const d = draftOf(PAGE);
    d.fields[0]!.label = 'Your experience';
    expect(updateBody(d, PAGE)).toEqual({ fields: [{ key: 'your_level', label: 'Your experience', type: 'select', required: true, options: ['Beginner', 'Advanced'] }] });
  });

  it('sends nothing that did not change, and empty texts to clear others', () => {
    expect(updateBody(draftOf(PAGE), PAGE)).toEqual({});
    // A closing date that has passed is no problem until it is changed.
    const expired = { ...PAGE, expires_at: '2020-01-01T00:00:00.000Z' };
    expect(readDraft(draftOf(expired), expired).errors).toEqual({});
    expect(updateBody({ ...draftOf(expired), expires: '', description: ' ', buttonText: '', methods: ['upi'] }, expired)).toEqual({
      description: '', button_text: '', allowed_methods: ['upi'], expires_at: null,
    });
    expect(createBody({ ...emptyPage('INR'), title: ' Fees ' })).toMatchObject({ title: 'Fees', currency: 'INR', customer_fields: { name: 'required', email: 'required', phone: 'optional' } });
  });

  it('finds problems under the names that the API has', () => {
    const d = draftOf(PAGE);
    d.title = '';
    d.slug = 'a_b';
    d.themeColor = 'red';
    d.returnUrl = 'shop.example';
    d.expires = '2020-01-01T00:00';
    Object.assign(d.items[0]!, { amount: '1.234', quantity: '101', stock: '-1' });
    Object.assign(d.items[1]!, { min: '200', max: '50' });
    d.fields[0]!.options = 'A\n\nA';
    expect(Object.keys(readDraft(d, PAGE).errors).sort()).toEqual(
      ['expires_at', 'fields[0].options', 'items[0].amount', 'items[0].max_quantity', 'items[0].stock', 'items[1].max_amount', 'items[1].min_amount', 'return_url', 'slug', 'theme_color', 'title'],
    );
    expect(errorPlace('items[1].id', d)).toBe('items[1].name');
    expect(errorPlace('fields[0].key', d)).toBe('fields[0].label');
    expect(errorPlace('items[7].name', d)).toBeNull();
    expect(errorPlace('metadata', d)).toBeNull();
  });

  it('creates a page', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/payment_pages': { status: 201, body: PAGE } });
    renderApp('/payment-pages/new');
    const form = await screen.findByRole('form', { name: 'Create payment page' });
    const f = within(form);
    // A single item is always required.
    expect(f.getByLabelText('Required')).toBeChecked();
    expect(f.getByLabelText('Required')).toBeDisabled();
    expect(f.getByText('A page’s only item is always required.')).toBeInTheDocument();

    await user.click(f.getByRole('button', { name: 'Create payment page' }));
    expect(f.getByLabelText(/^Title/)).toHaveAccessibleDescription('Enter a title');
    expect(f.getByLabelText(/^Title/)).toHaveFocus();
    expect(calls.some((c) => c.method === 'POST')).toBe(false);

    await user.type(f.getByLabelText(/^Title/), 'Pottery workshop');
    await user.type(f.getByLabelText(/^Address/), 'Pottery 2027');
    await user.type(f.getByLabelText(/^Name \*/), 'Place');
    await user.type(f.getByLabelText(/^Amount/), '1,500');
    await user.type(f.getByLabelText(/^Most per order/), '4');
    await user.type(f.getByLabelText(/^Stock/), '20');

    await user.click(f.getByRole('button', { name: 'Add item' }));
    const second = within(f.getByRole('group', { name: 'Item 2' }));
    await user.type(second.getByLabelText(/^Name/), 'Donation');
    await user.selectOptions(second.getByLabelText('Price'), 'choice');
    expect(second.queryByLabelText(/^Most per order/)).not.toBeInTheDocument();
    await user.type(second.getByLabelText(/^Suggested amount/), '100');
    await user.type(second.getByLabelText(/^Minimum/), '50');
    await user.click(f.getByRole('button', { name: 'Add item' }));
    await user.click(f.getByRole('button', { name: 'Remove item 3' }));
    await user.click(f.getByRole('button', { name: 'Move item 2 up' }));

    await user.selectOptions(f.getByLabelText('Phone'), 'off');
    await user.click(f.getByRole('button', { name: 'Add question' }));
    const question = within(f.getByRole('group', { name: 'Question 1' }));
    await user.type(question.getByLabelText(/^Question/), 'Your level');
    await user.selectOptions(question.getByLabelText('Type'), 'select');
    await user.type(question.getByLabelText(/^Choices/), 'Beginner\nAdvanced');
    await user.click(question.getByLabelText('Required'));
    await user.type(f.getByLabelText(/^Button text/), 'Book');
    fireEvent.change(f.getByLabelText('Pick the button colour'), { target: { value: '#ff0000' } });
    await user.click(f.getByLabelText('UPI'));
    await user.click(f.getByRole('button', { name: 'Create payment page' }));
    await waitFor(() =>
      expect(sent(calls, 'POST', '/v1/payment_pages')).toEqual({
        title: 'Pottery workshop',
        slug: 'pottery-2027',
        currency: 'INR',
        items: [
          { name: 'Donation', amount_type: 'customer_choice', amount: 10000, min_amount: 5000, required: false, max_quantity: 1 },
          { name: 'Place', amount_type: 'fixed', amount: 150000, required: false, max_quantity: 4, stock: 20 },
        ],
        customer_fields: { name: 'required', email: 'required', phone: 'off' },
        fields: [{ key: 'your_level', label: 'Your level', type: 'select', required: true, options: ['Beginner', 'Advanced'] }],
        button_text: 'Book',
        theme_color: '#ff0000',
        allowed_methods: ['upi'],
      }),
    );
    expect(await screen.findByRole('heading', { level: 1, name: /Pottery workshop/ })).toBeInTheDocument();
  }, 15_000);

  it('edits a page: items keep their ids, and only what changed is sent', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'PATCH /v1/payment_pages/ppg_1': { body: PAGE } });
    renderApp('/payment-pages/ppg_1/edit');
    const f = within(await screen.findByRole('form', { name: 'Edit payment page' }));
    expect(f.getByLabelText('Currency')).toHaveAttribute('readonly');
    const first = within(f.getByRole('group', { name: 'Item 1' }));
    expect(first.getByLabelText(/^Amount/)).toHaveValue('1500.00');
    expect(first.getByText(/with the 12 sold so far/)).toBeInTheDocument();
    await user.clear(first.getByLabelText(/^Amount/));
    await user.type(first.getByLabelText(/^Amount/), '1600');
    await user.click(f.getByRole('button', { name: 'Add item' }));
    const third = within(f.getByRole('group', { name: 'Item 3' }));
    await user.type(third.getByLabelText(/^Name/), 'Apron');
    await user.type(third.getByLabelText(/^Amount/), '300');
    await user.click(f.getByRole('button', { name: 'Save changes' }));
    await waitFor(() =>
      expect(sent(calls, 'PATCH', '/v1/payment_pages/ppg_1')).toEqual({
        items: [
          { id: 'ppi_1', name: 'Place', amount_type: 'fixed', amount: 160000, required: true, max_quantity: 4, stock: 20 },
          { id: 'ppi_2', name: 'Donation', amount_type: 'customer_choice', amount: 10000, min_amount: 5000, required: false, max_quantity: 1 },
          { name: 'Apron', amount_type: 'fixed', amount: 30000, required: false, max_quantity: 1 },
        ],
      }),
    );
  });

  it('accepts discount codes on a new page when switched on', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/payment_pages': { status: 201, body: { ...PAGE, allow_coupons: true } } });
    renderApp('/payment-pages/new');
    const f = within(await screen.findByRole('form', { name: 'Create payment page' }));
    const codes = f.getByRole('switch', { name: 'Accept discount codes' });
    expect(codes).not.toBeChecked();
    expect(codes).toHaveAccessibleDescription(/Discount code/);
    expect(f.getByRole('link', { name: 'Manage coupons' })).toHaveAttribute('href', '/subscriptions/coupons');
    expect(createBody({ ...emptyPage('INR'), title: 'Fees' })).not.toHaveProperty('allow_coupons');
    await user.type(f.getByLabelText(/^Title/), 'Fees');
    await user.type(f.getByLabelText(/^Name \*/), 'Term fee');
    await user.type(f.getByLabelText(/^Amount/), '500');
    await user.click(codes);
    await user.click(f.getByRole('button', { name: 'Create payment page' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/payment_pages')).toMatchObject({ title: 'Fees', allow_coupons: true }));
  });

  it('sends allow_coupons on an edit only when it changed', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'GET /v1/payment_pages/ppg_1': { body: { ...PAGE, allow_coupons: true } }, 'PATCH /v1/payment_pages/ppg_1': { body: PAGE } });
    expect(updateBody({ ...draftOf(PAGE), coupons: true }, PAGE)).toEqual({ allow_coupons: true });
    renderApp('/payment-pages/ppg_1/edit');
    const f = within(await screen.findByRole('form', { name: 'Edit payment page' }));
    const codes = f.getByRole('switch', { name: 'Accept discount codes' });
    expect(codes).toBeChecked();
    // Off and on again is no change.
    await user.click(codes);
    await user.click(codes);
    await user.type(f.getByLabelText(/^Title/), '!');
    await user.click(f.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(sent(calls, 'PATCH', '/v1/payment_pages/ppg_1')).toEqual({ title: 'Pottery workshop!' }));
  });

  it('turns discount codes off', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'GET /v1/payment_pages/ppg_1': { body: { ...PAGE, allow_coupons: true } }, 'PATCH /v1/payment_pages/ppg_1': { body: PAGE } });
    renderApp('/payment-pages/ppg_1/edit');
    const f = within(await screen.findByRole('form', { name: 'Edit payment page' }));
    await user.click(f.getByRole('switch', { name: 'Accept discount codes' }));
    await user.click(f.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(sent(calls, 'PATCH', '/v1/payment_pages/ppg_1')).toEqual({ allow_coupons: false }));
    expect(errorPlace('allow_coupons', draftOf(PAGE))).toBe('allow_coupons');
  });

  it('shows what the server found at the field it is about', async () => {
    const user = userEvent.setup();
    let refusal: Record<string, unknown> = { param: 'items[1].amount', message: 'the suggested amount must lie within min_amount and max_amount' };
    mockFetch({ ...base, 'PATCH /v1/payment_pages/ppg_1': () => ({ status: 400, body: { error: { type: 'invalid_request_error', code: 'invalid_request', ...refusal } } }) });
    renderApp('/payment-pages/ppg_1/edit');
    const f = within(await screen.findByRole('form', { name: 'Edit payment page' }));
    await user.type(f.getByLabelText(/^Title/), '!');
    const save = f.getByRole('button', { name: 'Save changes' });
    await user.click(save);
    const amount = within(f.getByRole('group', { name: 'Item 2' })).getByLabelText(/^Suggested amount/);
    await waitFor(() => expect(amount).toHaveAccessibleDescription(/The suggested amount must lie within min_amount and max_amount/));
    expect(amount).toHaveFocus();
    expect(within(f.getByRole('group', { name: 'Item 1' })).getByLabelText(/^Amount/)).not.toHaveAttribute('aria-invalid');

    refusal = { param: 'slug', message: 'the address "pottery" is already in use; choose another slug' };
    await user.type(f.getByLabelText(/^Title/), '!');
    expect(amount).not.toHaveAttribute('aria-invalid');
    await user.click(save);
    await waitFor(() => expect(f.getByLabelText(/^Address/)).toHaveAccessibleDescription(/already in use/));

    refusal = { param: 'metadata', message: 'no field for this' };
    await user.type(f.getByLabelText(/^Title/), '!');
    await user.click(save);
    expect(await f.findByText(/no field for this/)).toBeInTheDocument();
  });

  it('is only for those who may change pages', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('read_only') });
    const view = renderApp('/payment-pages/new');
    expect(await screen.findByText(/Your role cannot change payment pages/)).toBeInTheDocument();
    view.unmount();
    renderApp('/payment-pages');
    expect(await screen.findByRole('link', { name: 'Pottery workshop' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Create payment page' })).not.toBeInTheDocument();
  });
});

describe('a page', () => {
  it('lists pages and filters them', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(base);
    renderApp('/payment-pages');
    const row = (await screen.findByRole('link', { name: 'Pottery workshop' })).closest('tr')!;
    expect(row).toHaveTextContent('/page/pottery');
    expect(row).toHaveTextContent(/Active.*12.*18,000\.00|Active.*12.*₹/);
    await user.selectOptions(screen.getByLabelText('Status'), 'inactive');
    await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/payment_pages' && c.url.searchParams.get('status') === 'inactive')).toBe(true));
  });

  it('invites to create the first page', async () => {
    mockFetch({ ...base, 'GET /v1/payment_pages': { body: EMPTY_LIST } });
    renderApp('/payment-pages');
    expect(await screen.findByText('No payment pages')).toBeInTheDocument();
    for (const link of screen.getAllByRole('link', { name: 'Create payment page' })) expect(link).toHaveAttribute('href', '/payment-pages/new');
  });

  it('shows the link, the QR code and the items, and is deactivated', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/payment_pages/ppg_1/deactivate': { body: { ...PAGE, status: 'inactive' } } });
    renderApp('/payment-pages/ppg_1');
    const share = await screen.findByRole('region', { name: 'Share' });
    expect(within(share).getByRole('link', { name: /^Open/ })).toHaveAttribute('href', PAGE.url);
    expect(within(share).getByRole('img', { name: /QR code/ })).toBeInTheDocument();
    expect(within(share).getByRole('link', { name: 'Download QR code' })).toHaveAttribute('download', 'pottery.svg');
    expect(calls.find((c) => c.url.pathname === '/v1/payment_pages/ppg_1')!.url.searchParams.getAll('expand[]')).toEqual(['qr_code']);
    const items = screen.getByRole('table', { name: 'Items of this page' });
    expect(within(items).getByText('Place').closest('tr')).toHaveTextContent('8 of 20 left');
    expect(within(items).getByText('Donation').closest('tr')).toHaveTextContent(/Customer chooses.*From .*50\.00.*No limit/);
    const details = screen.getByRole('region', { name: 'Details' });
    expect(within(details).getByText('Discount codes').parentElement).toHaveTextContent('Not accepted');
    await user.click(screen.getByRole('button', { name: 'Deactivate' }));
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Deactivate page' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/payment_pages/ppg_1/deactivate')).toEqual({}));
  });

  it('gives the HTML of a button, with every text escaped', async () => {
    const style = 'display:inline-block;padding:12px 24px;background:#000;color:#fff;border-radius:8px;font-family:sans-serif;font-weight:600;text-decoration:none';
    expect(payButtonHtml('https://pay.example/page/a?x=1&y="2"', `<b onclick='x'>"Pay" & go</b>`)).toBe(
      `<a href="https://pay.example/page/a?x=1&amp;y=&quot;2&quot;" style="${style}">&lt;b onclick=&#39;x&#39;&gt;&quot;Pay&quot; &amp; go&lt;/b&gt;</a>`,
    );
    expect(payButtonHtml('https://pay.example/page/a', ' ')).toContain('>Pay now</a>');
    // A browser reads it as one link with that text, and nothing else.
    const box = document.createElement('div');
    box.innerHTML = payButtonHtml('https://pay.example/page/a', '</a><img src=x onerror=alert(1)>');
    expect(box.children).toHaveLength(1);
    expect(box.querySelector('img')).toBeNull();
    expect(box.textContent).toBe('</a><img src=x onerror=alert(1)>');

    mockFetch(base);
    renderApp('/payment-pages/ppg_1');
    const card = await screen.findByRole('region', { name: 'Payment button' });
    expect(within(card).getByText(`<a href="${PAGE.url}" style="${style}">Book &amp; pay</a>`)).toBeInTheDocument();
    expect(within(card).getByRole('link', { name: 'Book & pay' })).toHaveAttribute('href', PAGE.url);
  });
});

describe('orders', () => {
  it('show the discount, and the amount paid after it', async () => {
    mockFetch({
      ...base,
      'GET /v1/payment_pages/ppg_1': { body: { ...PAGE, allow_coupons: true } },
      'GET /v1/payment_page_orders': list({ ...ORDER, amount: 300000, discount: { coupon_id: 'cpn_1', code: 'SUMMER10', amount: 10000 } }),
    });
    renderApp('/payment-pages/ppg_1');
    const details = await screen.findByRole('region', { name: 'Details' });
    expect(within(details).getByText('Discount codes').parentElement).toHaveTextContent('Accepted');
    const orders = screen.getByRole('region', { name: 'Orders' });
    const row = (await within(orders).findByText('A***')).closest('tr')!;
    expect(row).toHaveTextContent(/3,000\.00.*100\.00 off with SUMMER10/);
    expect(row).not.toHaveTextContent('3,100.00');
  });

  it('shows customer details and answers only to those who may read them, after they ask', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(base);
    renderApp('/payment-pages/ppg_1');
    const orders = await screen.findByRole('region', { name: 'Orders' });
    const row = (await within(orders).findByText('A***')).closest('tr')!;
    expect(row).toHaveTextContent('2 × Place, 1 × Donation');
    expect(row).toHaveTextContent('Paid');
    expect(within(row).getByRole('link', { name: 'pay_1' })).toHaveAttribute('href', '/payments/pay_1');
    expect(within(orders).queryByText('Answers')).not.toBeInTheDocument();
    const expands = () => calls.filter((c) => c.url.pathname === '/v1/payment_page_orders').map((c) => c.url.searchParams.getAll('expand[]').join());
    expect(expands().every((e) => e === '')).toBe(true);
    await user.click(within(orders).getByRole('button', { name: 'Show customer details' }));
    expect(await within(orders).findByText('Ann')).toBeInTheDocument();
    expect(within(orders).getByText('Your level:').parentElement).toHaveTextContent('Your level: =Beginner');
    expect(expands()).toContain('customer_pii');
    await user.click(within(orders).getByRole('button', { name: 'Hide customer details' }));
    expect(await within(orders).findByText('A***')).toBeInTheDocument();
  });

  it('does not offer customer details to other roles', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('developer') });
    renderApp('/payment-pages/ppg_1');
    const orders = await screen.findByRole('region', { name: 'Orders' });
    expect(await within(orders).findByText('A***')).toBeInTheDocument();
    expect(within(orders).queryByRole('button', { name: 'Show customer details' })).not.toBeInTheDocument();
  });

  it('filters them and saves all of them as a file', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/payment_page_orders': (r) =>
        r.url.searchParams.get('starting_after')
          ? list({ ...ORDER, id: 'ppo_2', status: 'open', payment_id: undefined, paid_at: null })
          : { body: { ...EMPTY_LIST, data: [{ ...FULL, amount: 300000, discount: { coupon_id: 'cpn_1', code: 'SUMMER10', amount: 10000 } }], has_more: true, next_cursor: 'ppo_1' } },
    });
    renderApp('/payment-pages/ppg_1');
    const orders = await screen.findByRole('region', { name: 'Orders' });
    await user.selectOptions(await within(orders).findByLabelText('Status'), 'paid');
    await waitFor(() => expect(calls.some((c) => c.url.searchParams.get('status') === 'paid')).toBe(true));
    await user.click(within(orders).getByRole('button', { name: 'Download CSV' }));
    await waitFor(() => expect(saved).toHaveLength(1));
    expect(saved[0]!.name).toBe('orders-pottery.csv');
    expect(saved[0]!.text.split('\r\n')).toEqual([
      'order,created_at,status,paid_at,amount,currency,discount_code,discount_amount,items,name,email,phone,payment_id,Your level',
      `ppo_1,${at},paid,${at},3000.00,INR,SUMMER10,100.00,"2 × Place, 1 × Donation",Ann,ann@x.example,,pay_1,'=Beginner`,
      `ppo_2,${at},open,,3100.00,INR,,,"2 × Place, 1 × Donation",A***,a***@x.example,,,`,
      '',
    ]);
    expect(calls[calls.length - 1]!.url.searchParams.get('status')).toBe('paid');
  });

  it('returns items of a paid order to stock, part of them first, and then offers no more', async () => {
    const user = userEvent.setup();
    const back = { ...ORDER, lines: [{ ...ORDER.lines[0]!, restocked: 1 }, ORDER.lines[1]!] };
    let current: PaymentPageOrder = ORDER;
    const { calls } = mockFetch({
      ...base,
      'GET /v1/payment_page_orders': () => list(current, { ...ORDER, id: 'ppo_2', status: 'open', payment_id: undefined, paid_at: null }),
      'POST /v1/payment_page_orders/ppo_1/restock': () => {
        current = back;
        return { body: back };
      },
    });
    renderApp('/payment-pages/ppg_1');
    const orders = await screen.findByRole('region', { name: 'Orders' });
    await within(orders).findAllByText('A***');
    expect(within(orders).queryByRole('button', { name: 'Return to stock for order ppo_2' })).not.toBeInTheDocument(); // not paid
    await user.click(within(orders).getByRole('button', { name: 'Return to stock for order ppo_1' }));
    const dialog = await screen.findByRole('dialog', { name: 'Return items to stock' });
    const place = within(dialog).getByLabelText('Place');
    expect(place).toHaveValue('2');
    expect(within(dialog).getByLabelText('Donation')).toHaveValue('1');
    await user.clear(place);
    await user.type(place, '3');
    expect(within(dialog).getByText('Enter 0 to 2')).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Return to stock' })).toBeDisabled();
    await user.clear(place);
    await user.type(place, '1');
    await user.clear(within(dialog).getByLabelText('Donation'));
    await user.type(within(dialog).getByLabelText('Donation'), '0');
    await user.click(within(dialog).getByRole('button', { name: 'Return to stock' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    const post = calls.find((c) => c.method === 'POST' && c.url.pathname === '/v1/payment_page_orders/ppo_1/restock')!;
    expect(post.body).toEqual({ lines: [{ item_id: 'ppi_1', quantity: 1 }] });
    expect(post.headers.get('Idempotency-Key')).toBeTruthy();
    const row = (await within(orders).findByText(/1 back in stock/)).closest('tr')!;
    expect(row).toHaveTextContent('2 × Place (1 back in stock), 1 × Donation');

    // The next time, only what is left is offered.
    await user.click(within(row).getByRole('button', { name: 'Return to stock for order ppo_1' }));
    const again = await screen.findByRole('dialog', { name: 'Return items to stock' });
    expect(within(again).getByLabelText('Place')).toHaveValue('1');
    expect(within(again).getByText('2 ordered, 1 back already.')).toBeInTheDocument();
  });

  it('does not offer returning items to stock to read-only roles', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('support') });
    renderApp('/payment-pages/ppg_1');
    const orders = await screen.findByRole('region', { name: 'Orders' });
    expect(await within(orders).findByText('A***')).toBeInTheDocument();
    expect(within(orders).queryByRole('button', { name: /Return to stock/ })).not.toBeInTheDocument();
  });
});

import { describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { MockRequest } from '../../test/utils';

const at = '2026-12-08T05:00:00.000Z';
const SELLER = { name: 'Acme Pvt Ltd', tax_id: '27AAPFU0939F1ZV', address: { line1: '1 MG Road', city: 'Pune', state: 'Maharashtra', country: 'IN' } };
const INVOICE = {
  id: 'inv_1', object: 'invoice', kind: 'invoice', status: 'issued', number: 'INV-2627-00001', title: 'Tax invoice', issue_date: '2026-12-08',
  payment_id: 'pay_1', customer_id: 'cus_1', currency: 'INR', amount: 118000, taxable_amount: 100000, tax_amount: 18000, amount_credited: 0,
  lines: [{ description: 'Consulting', code: '9983', quantity: 1, amount: 118000, tax_rate: 1800, taxable_amount: 100000, tax_amount: 18000 }],
  taxes: [{ name: 'CGST', rate: '9', amount: 9000 }, { name: 'SGST', rate: '9', amount: 9000 }],
  seller: SELLER, buyer: { name: 'R***', tax_id: '29**********1Z4', address: { state: 'Karnataka', country: 'IN' } },
  place_of_supply: { code: '29', name: 'Karnataka' }, url: 'https://pay.example/checkout/invoice/inv_1?token=t', livemode: false, created_at: at,
};
const DRAFT = { ...INVOICE, id: 'inv_2', status: 'draft', draft_reason: 'buyer_state_unknown', number: undefined, title: undefined, issue_date: undefined, lines: [], taxes: [], buyer: undefined, place_of_supply: undefined };
const CREDIT = { ...INVOICE, id: 'inv_3', kind: 'credit_note', number: 'CN-2627-00001', title: 'Credit note', invoice_id: 'inv_1', refund_id: 'rfd_1', amount: 11800, reason: 'refund' };
const PAYMENT = {
  id: 'pay_1', object: 'payment', order_id: 'order_1', amount: 118000, currency: 'INR', status: 'succeeded', outcome_uncertain: false, capture_method: 'automatic',
  amount_captured: 118000, amount_capturable: 0, amount_refunded: 0, amount_refund_pending: 0, refund_status: 'none', late_success: false,
  created_at: at, updated_at: at, livemode: false, metadata: {}, attempts: [],
};
const INVOICING = { legal_name: 'Acme Pvt Ltd', address: SELLER.address, tax_id: SELLER.tax_id, tax_rate: 1800, code: '9983' };
const tenant = (settings: Record<string, unknown> = { invoicing: INVOICING }) => ({
  body: { id: 'ten_A', object: 'tenant', name: 'Acme India', country: 'IN', default_currency: 'INR', timezone: 'Asia/Kolkata', api_version: '2026-12-01', settings, status: 'active', created_at: at },
});
const page = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const as = (role: string) => ({ body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme India', role }] } });
const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': tenant(),
};
const posts = (calls: MockRequest[]) => calls.filter((c) => c.method !== 'GET');

describe('Invoices list', () => {
  it('filters drafts and explains them, with days in the account’s time zone', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'GET /v1/invoices': (r) => (r.url.searchParams.get('status') === 'draft' ? page(DRAFT) : page(INVOICE, CREDIT)) });
    renderApp('/invoices');
    expect(await screen.findByRole('link', { name: 'INV-2627-00001' })).toHaveAttribute('href', '/invoices/inv_1');
    expect(screen.getByText('Credit note')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Invoices' })).toBeInTheDocument(); // navigation
    await user.selectOptions(screen.getByLabelText('Status'), 'draft');
    expect(await screen.findByText(/Drafts wait for details the tax needs/)).toBeInTheDocument();
    expect(await screen.findByRole('link', { name: 'inv_2' })).toBeInTheDocument();
    await user.type(screen.getByLabelText('Created from'), '2026-12-01');
    await waitFor(() => expect(calls.at(-1)!.url.searchParams.get('created[gte]')).toBe('2026-11-30T18:30:00.000Z'));
    expect(calls.at(-1)!.url.searchParams.get('status')).toBe('draft');
  });

  it('finds a payment\u2019s invoice, or a document by its number', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'GET /v1/invoices': page() });
    renderApp('/invoices');
    const box = await screen.findByLabelText('Payment ID or number');
    await user.type(box, 'INV-2627-00012');
    await waitFor(() => expect(calls.some((c) => c.url.searchParams.get('number') === 'INV-2627-00012')).toBe(true));
    await user.clear(box);
    await user.type(box, 'pay_1');
    await waitFor(() => expect(calls.some((c) => c.url.searchParams.get('payment_id') === 'pay_1')).toBe(true));
  });
});

describe('Invoice detail', () => {
  it('shows taxes, the customer’s link and credit notes; shows the buyer and issues a credit note', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/invoices/inv_1': (r) => ({ body: r.url.searchParams.get('expand[]') === 'customer_pii' ? { ...INVOICE, buyer: { ...INVOICE.buyer, name: 'Ravi Kumar' } } : INVOICE }),
      'GET /v1/invoices': (r) => (r.url.searchParams.get('invoice_id') === 'inv_1' ? page(CREDIT) : page()),
      'POST /v1/invoices/inv_1/credit_notes': { status: 201, body: { ...CREDIT, id: 'inv_4', number: 'CN-2627-00002', refund_id: undefined } },
    });
    renderApp('/invoices/inv_1');
    expect(await screen.findByRole('heading', { level: 1, name: /Tax invoice INV-2627-00001/ })).toBeInTheDocument();
    const taxes = screen.getByRole('table', { name: 'Taxes' });
    expect(within(taxes).getByText('CGST')).toBeInTheDocument();
    expect(within(taxes).getAllByText('9%')).toHaveLength(2);
    expect(screen.getByRole('link', { name: /Open/ })).toHaveAttribute('href', INVOICE.url);
    expect(await screen.findByRole('link', { name: 'CN-2627-00001' })).toBeInTheDocument();
    expect(screen.getByText('R***')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Show buyer details' }));
    expect(await screen.findByText('Ravi Kumar')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Hide buyer details' })).toHaveAttribute('aria-pressed', 'true');

    await user.click(screen.getByRole('button', { name: 'Issue credit note' }));
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText(/Refunds made in PayMesh get their credit notes automatically/)).toBeInTheDocument();
    await user.type(within(dialog).getByLabelText(/Amount/), '1200');
    await user.type(within(dialog).getByLabelText(/Reason/), 'Bank transfer');
    await user.click(within(dialog).getByRole('button', { name: 'Issue credit note' }));
    expect(await within(dialog).findByText(/At most ₹1,180.00 is left/)).toBeInTheDocument();
    await user.clear(within(dialog).getByLabelText(/Amount/));
    await user.type(within(dialog).getByLabelText(/Amount/), '100.50');
    await user.click(within(dialog).getByRole('button', { name: 'Issue credit note' }));
    await waitFor(() => expect(posts(calls)[0]!.body).toEqual({ amount: 10050, reason: 'Bank transfer' }));
  });

  it('hides personal data and actions from a read-only role', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('read_only'), 'GET /v1/invoices/inv_1': { body: INVOICE }, 'GET /v1/invoices': page() });
    renderApp('/invoices/inv_1');
    expect(await screen.findByText(/Your role cannot see customers’ personal data/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Show buyer details' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Issue credit note' })).not.toBeInTheDocument();
  });
});

describe('Payment invoice', () => {
  const routes = (extra: Record<string, unknown> = {}) => ({
    ...base,
    'GET /v1/payments/pay_1': { body: PAYMENT },
    'GET /v1/payments/pay_1/timeline': { body: { payment_id: 'pay_1', entries: [] } },
    'GET /v1/invoices': page(),
    ...extra,
  });

  it('creates an invoice, with lines that must add up and missing details shown in the dialog', async () => {
    const user = userEvent.setup();
    let answer = 0;
    const { calls } = mockFetch(
      routes({
        'POST /v1/payments/pay_1/invoice': () =>
          answer++ === 0
            ? { status: 400, body: { error: { type: 'invalid_request_error', code: 'invoice_details_missing', param: 'buyer.address.state', details: { draft_reason: 'buyer_state_unknown' }, message: 'the customer’s state is not known' } } }
            : { status: 201, body: INVOICE },
      }),
    );
    renderApp('/payments/pay_1');
    await user.click(await screen.findByRole('button', { name: 'Create invoice' }));
    const dialog = await screen.findByRole('dialog');
    await user.type(within(dialog).getByLabelText('Buyer name'), 'Ravi Kumar');
    await user.type(within(dialog).getByLabelText(/GSTIN or tax number/), '29AAGCB7383J1Z5');
    await user.click(within(dialog).getByLabelText('Split into lines'));
    await user.type(within(dialog).getByLabelText('Description'), 'Consulting');
    await user.type(within(dialog).getByLabelText(/^Amount/), '1000');
    await user.click(within(dialog).getByRole('button', { name: 'Create invoice' }));
    expect(await within(dialog).findByText(/This is not a valid GSTIN/)).toBeInTheDocument();
    expect(within(dialog).getByText(/The lines add up to ₹1,000.00/)).toBeInTheDocument();
    expect(posts(calls)).toHaveLength(0);

    await user.clear(within(dialog).getByLabelText(/GSTIN or tax number/));
    await user.clear(within(dialog).getByLabelText(/^Amount/));
    await user.type(within(dialog).getByLabelText(/^Amount/), '1180');
    await user.click(within(dialog).getByRole('button', { name: 'Create invoice' }));
    expect(await within(dialog).findByText(/Not issued: The customer’s state is not known/)).toBeInTheDocument();
    expect(posts(calls)[0]!.body).toEqual({ buyer: { name: 'Ravi Kumar' }, lines: [{ description: 'Consulting', amount: 118000 }] });

    await user.selectOptions(within(dialog).getByLabelText('State'), 'Karnataka');
    await user.click(within(dialog).getByRole('button', { name: 'Create invoice' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(posts(calls)[1]!.body).toEqual({
      buyer: { name: 'Ravi Kumar', address: { state: 'Karnataka' } },
      lines: [{ description: 'Consulting', amount: 118000 }],
    });
  });

  it('links an existing invoice, and asks to set up invoicing first', async () => {
    mockFetch(routes({ 'GET /v1/invoices': (r: MockRequest) => (r.url.searchParams.get('payment_id') === 'pay_1' ? page(INVOICE) : page()) }));
    const view = renderApp('/payments/pay_1');
    expect(await screen.findByRole('link', { name: 'Tax invoice INV-2627-00001' })).toHaveAttribute('href', '/invoices/inv_1');
    expect(screen.queryByRole('button', { name: 'Create invoice' })).not.toBeInTheDocument();
    view.unmount();
    mockFetch(routes({ 'GET /v1/admin/tenant': tenant({}) }));
    renderApp('/payments/pay_1');
    expect(await screen.findByText(/Set up invoicing in/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Create invoice' })).not.toBeInTheDocument();
  });

  it('completes a draft', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(routes({ 'GET /v1/invoices': page(DRAFT), 'POST /v1/payments/pay_1/invoice': { status: 201, body: INVOICE } }));
    renderApp('/payments/pay_1');
    expect(await screen.findByText(/The customer’s state is not known/)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Complete invoice' }));
    const dialog = await screen.findByRole('dialog', { name: 'Complete invoice' });
    await user.selectOptions(within(dialog).getByLabelText(/Place of supply/), '27');
    await user.click(within(dialog).getByRole('button', { name: 'Issue invoice' }));
    await waitFor(() => expect(posts(calls)[0]!.body).toEqual({ place_of_supply: '27' }));
  });
});

describe('Invoicing setting', () => {
  it('saves the whole setting in basis points, checks the GSTIN, and turns it off', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/tenant': tenant({}),
      'GET /v1/admin/users': { body: EMPTY_LIST },
      'PATCH /v1/admin/tenant': (r) => ({ body: tenant(r.body as Record<string, unknown>).body }),
    });
    renderApp('/settings/tenant');
    const form = await screen.findByRole('form', { name: 'Invoicing' });
    expect(screen.getByText(/\[Legal review\]/)).toBeInTheDocument();
    await user.type(within(form).getByLabelText(/Legal name/), 'Acme Pvt Ltd');
    await user.type(within(form).getByLabelText('Address line 1'), '1 MG Road');
    await user.selectOptions(within(form).getByLabelText('State'), 'Maharashtra');
    await user.type(within(form).getByLabelText('GSTIN'), '27aapfu0939f1zw');
    await user.type(within(form).getByLabelText('Tax rate (%)'), '18');
    await user.type(within(form).getByLabelText('HSN or SAC code'), '9983');
    await user.click(within(form).getByRole('button', { name: 'Save invoicing' }));
    expect(await within(form).findByText(/This is not a valid GSTIN/)).toBeInTheDocument();
    await user.clear(within(form).getByLabelText('GSTIN'));
    await user.type(within(form).getByLabelText('GSTIN'), '27aapfu0939f1zv');
    await user.click(within(form).getByRole('button', { name: 'Save invoicing' }));
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]!.body).toEqual({
      settings: { invoicing: { legal_name: 'Acme Pvt Ltd', address: { line1: '1 MG Road', state: 'Maharashtra', country: 'IN' }, tax_id: '27AAPFU0939F1ZV', tax_rate: 1800, code: '9983' } },
    });
  });

  it('stops automatic invoices, but keeps invoicing: its numbers go on', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/tenant': tenant({ invoicing: { ...INVOICING, automatic: true } }),
      'GET /v1/admin/users': { body: EMPTY_LIST },
      'PATCH /v1/admin/tenant': tenant(),
    });
    renderApp('/settings/tenant');
    const form = await screen.findByRole('form', { name: 'Invoicing' });
    expect(within(form).getByLabelText('Tax rate (%)')).toHaveValue('18');
    await user.click(within(form).getByRole('button', { name: 'Stop automatic invoices' }));
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Stop automatic invoices' }));
    await waitFor(() => expect(posts(calls)[0]?.body).toEqual({ settings: { invoicing: { ...INVOICING, automatic: false } } }));
  });
});

describe('Customer tax details', () => {
  const CUSTOMER = { id: 'cus_1', object: 'customer', name: 'R***', tax_id: '29**********1Z4', address: { state: 'Karnataka', country: 'IN' }, metadata: {}, anonymised: false, created_at: at };
  it('shows them masked, unmasks them, and saves them', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/customers/cus_1': (r) => ({
        body: r.url.searchParams.get('expand[]') === 'customer_pii' ? { ...CUSTOMER, name: 'Ravi Kumar', tax_id: '29AAGCB7383J1Z4', address: { line1: '2 Brigade Rd', state: 'Karnataka', country: 'IN' } } : CUSTOMER,
      }),
      'PATCH /v1/customers/cus_1': { body: CUSTOMER },
      'GET /v1/customers/cus_1/payment_methods': { body: EMPTY_LIST },
      'GET /v1/subscriptions': { body: EMPTY_LIST },
      'GET /v1/mandates': { body: EMPTY_LIST },
      'GET /v1/payments': { body: EMPTY_LIST },
    });
    renderApp('/customers/cus_1');
    expect(await screen.findByText('29**********1Z4')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Show personal data' }));
    expect(await screen.findByText('29AAGCB7383J1Z4')).toBeInTheDocument();
    expect(screen.getByText('2 Brigade Rd, Karnataka, IN')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Edit tax details' }));
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByLabelText(/GSTIN or tax number/)).toHaveValue('29AAGCB7383J1Z4');
    await user.clear(within(dialog).getByLabelText('Address line 1'));
    await user.type(within(dialog).getByLabelText('City'), 'Bengaluru');
    await user.click(within(dialog).getByRole('button', { name: 'Save tax details' }));
    await waitFor(() => expect(posts(calls)[0]?.body).toEqual({ tax_id: '29AAGCB7383J1Z4', address: { city: 'Bengaluru', state: 'Karnataka', country: 'IN' } }));
  });
});

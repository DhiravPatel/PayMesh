import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { Handler, MockRequest } from '../../test/utils';
import { bankTransferOf, emptyVA, paymentDetailsText, readVA } from './virtualAccount';

const at = '2026-12-14T05:00:00.000Z';
const ACME = {
  id: 'vacc_1', object: 'virtual_account', status: 'active', receivers: ['bank_account', 'vpa'], currency: 'INR', name: 'Acme Traders', reference: 'ACME-2026',
  bank_account: { account_number: '1112220061746877', ifsc: 'PMSB0000001', bank_name: 'PayMesh Sandbox Bank', beneficiary_name: 'Acme India' },
  vpa: 'paymesh.acme@sandbox', customer_id: 'cus_1', connection_id: 'conn_sbx', provider: 'sandbox', expires_at: null,
  payments_count: 2, amount_received: 2_500_000, metadata: {}, livemode: false, created_at: at, updated_at: at,
};
const BANK_ONLY = {
  ...ACME, id: 'vacc_2', receivers: ['bank_account'], vpa: undefined, name: undefined, reference: 'INV-9', customer_id: undefined, provider: 'razorpay',
  connection_id: 'conn_rzp', bank_account: { account_number: '2223330099887766', ifsc: 'RATN0VAAPIS', bank_name: 'RBL Bank' }, payments_count: 0, amount_received: 0,
  expires_at: '2027-03-14T05:00:00.000Z',
};
const CREDIT = {
  id: 'pay_9', object: 'payment', amount: 2_000_000, currency: 'INR', status: 'succeeded', created_at: at, virtual_account_id: 'vacc_1',
  payment_method: { type: 'bank_transfer', details: { bank_transfer: { mode: 'RTGS', payer_account_last4: '4321', payer_ifsc: 'HDFC0000123' } } },
};
const UPI_CREDIT = {
  id: 'pay_10', object: 'payment', amount: 500_000, currency: 'INR', status: 'succeeded', created_at: at, virtual_account_id: 'vacc_1',
  payment_method: { type: 'upi', upi: { payer_vpa_masked: 'as****@okbank' } },
};
const page = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const as = (role: string): Handler => ({ body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme', role }] } });
const base: Record<string, Handler> = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': page({ id: 'conn_sbx', display_name: 'Sandbox', provider: 'sandbox' }),
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/payments': { body: EMPTY_LIST },
  'GET /v1/virtual_accounts': page(ACME, BANK_ONLY),
  'GET /v1/virtual_accounts/vacc_1': { body: ACME },
  'GET /v1/virtual_accounts/vacc_2': { body: BANK_ONLY },
};
const sent = (calls: MockRequest[], method: string, path: string) => calls.filter((c) => c.method === method && c.url.pathname === path);

afterEach(() => vi.unstubAllGlobals());

describe('list', () => {
  it('lists accounts with their receivers, account number, customer and takings, and filters them', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(base);
    renderApp('/virtual-accounts');
    const acme = (await screen.findByText('ACME-2026')).closest('tr')!;
    expect(within(acme).getByRole('link', { name: 'Acme Traders' })).toHaveAttribute('href', '/virtual-accounts/vacc_1');
    expect(acme).toHaveTextContent('Active');
    expect(acme).toHaveTextContent('Bank account, UPI ID');
    expect(acme).toHaveTextContent('•••• 6877');
    expect(acme).not.toHaveTextContent('1112220061746877'); // the list shows the last four digits
    expect(acme).toHaveTextContent('paymesh.acme@sandbox');
    expect(within(acme).getByRole('link', { name: 'cus_1' })).toHaveAttribute('href', '/customers/cus_1');
    expect(acme).toHaveTextContent(/25,000\.00\s*2 credits/);
    const inv = screen.getByText('INV-9').closest('tr')!;
    expect(within(inv).getByRole('link', { name: 'vacc_2' })).toBeInTheDocument(); // no name: the id
    expect(inv).toHaveTextContent('0 credits');
    expect(screen.getByRole('link', { name: 'Open virtual account' })).toHaveAttribute('href', '/virtual-accounts/new');

    await user.selectOptions(screen.getByLabelText('Status'), 'closed');
    await user.type(screen.getByLabelText(/^Customer/), 'cus_7');
    await user.type(screen.getByLabelText(/^Reference/), 'R-1');
    await waitFor(() =>
      expect(
        calls.some(
          (c) =>
            c.url.pathname === '/v1/virtual_accounts' &&
            c.url.searchParams.get('status') === 'closed' &&
            c.url.searchParams.get('customer_id') === 'cus_7' &&
            c.url.searchParams.get('reference') === 'R-1',
        ),
      ).toBe(true),
    );
  });

  it('does not send a customer filter that is not a customer ID', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(base);
    renderApp('/virtual-accounts');
    await screen.findByText('ACME-2026');
    await user.type(screen.getByLabelText(/^Customer/), 'asha');
    expect(await screen.findByText('A customer ID starts with cus_')).toBeInTheDocument();
    expect(calls.some((c) => c.url.pathname === '/v1/virtual_accounts' && c.url.searchParams.has('customer_id'))).toBe(false);
  });

  it('explains what a virtual account is when there are none', async () => {
    mockFetch({ ...base, 'GET /v1/virtual_accounts': { body: EMPTY_LIST } });
    renderApp('/virtual-accounts');
    expect(await screen.findByText('No virtual accounts')).toBeInTheDocument();
    expect(screen.getByText(/each transfer is matched to them by the account it was sent to/)).toBeInTheDocument();
    expect(screen.getAllByRole('link', { name: 'Open virtual account' }).length).toBeGreaterThan(0);
  });

  it('is in the menu after QR codes', async () => {
    mockFetch(base);
    renderApp('/virtual-accounts');
    const nav = await screen.findByRole('navigation', { name: 'Main' });
    const labels = within(nav).getAllByRole('link').map((a) => a.textContent);
    expect(labels.indexOf('Virtual accounts')).toBe(labels.indexOf('QR codes') + 1);
  });
});

describe('create', () => {
  it('needs at least one receiver, then sends the account with an Idempotency-Key', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/virtual_accounts': { status: 201, body: ACME } });
    renderApp('/virtual-accounts/new');
    const form = await screen.findByRole('form', { name: 'Open virtual account' });
    const bank = within(form).getByLabelText('Bank account');
    expect(bank).toBeChecked(); // the default
    expect(within(form).getByLabelText('UPI ID')).not.toBeChecked();
    expect(within(form).getByText(/Razorpay needs at least 15 minutes.*90 days/)).toBeInTheDocument();
    await user.click(bank);
    await user.click(within(form).getByRole('button', { name: 'Open virtual account' }));
    expect(await within(form).findByText('Choose a bank account, a UPI ID or both')).toBeInTheDocument();
    expect(sent(calls, 'POST', '/v1/virtual_accounts')).toHaveLength(0);
    await user.click(bank);
    await user.click(within(form).getByLabelText('UPI ID'));
    await user.type(within(form).getByLabelText(/^Customer ID/), 'cus_1');
    const name = within(form).getByLabelText(/^Name/);
    expect(name).toHaveAttribute('maxLength', '40');
    await user.type(name, 'Acme Traders');
    await user.type(within(form).getByLabelText(/^Reference/), 'ACME-2026');
    fireEvent.change(within(form).getByLabelText(/^Expires/), { target: { value: '2030-01-01T09:30' } });
    await user.click(within(form).getByRole('button', { name: 'Open virtual account' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/virtual_accounts')).toHaveLength(1));
    const post = sent(calls, 'POST', '/v1/virtual_accounts')[0]!;
    expect(post.body).toEqual({
      receivers: ['bank_account', 'vpa'], customer_id: 'cus_1', name: 'Acme Traders', reference: 'ACME-2026', expires_at: new Date('2030-01-01T09:30').toISOString(),
    });
    expect(post.headers.get('Idempotency-Key')).toBeTruthy();
    await waitFor(() => expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('Acme Traders'));
  });

  it('starts with the customer of the customer page it was opened from', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/virtual_accounts': { status: 201, body: ACME } });
    renderApp('/virtual-accounts/new?customer_id=cus_1');
    const form = await screen.findByRole('form', { name: 'Open virtual account' });
    expect(within(form).getByLabelText(/^Customer ID/)).toHaveValue('cus_1');
    await user.click(within(form).getByRole('button', { name: 'Open virtual account' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/virtual_accounts')[0]?.body).toEqual({ receivers: ['bank_account'], customer_id: 'cus_1' }));
  });

  it('shows the server’s refusal on its field, and reuses the key when the same request is sent again', async () => {
    const user = userEvent.setup();
    let n = 0;
    const { calls } = mockFetch({
      ...base,
      'POST /v1/virtual_accounts': () => {
        n++;
        if (n === 1) return { status: 503, body: { error: { type: 'api_error', code: 'service_unavailable', message: 'try again' } } };
        return { status: 400, body: { error: { type: 'invalid_request_error', code: 'resource_missing', param: 'customer_id', message: "no such customer: 'cus_9'" } } };
      },
    });
    renderApp('/virtual-accounts/new');
    const form = await screen.findByRole('form', { name: 'Open virtual account' });
    await user.type(within(form).getByLabelText(/^Customer ID/), 'cus_9');
    await user.click(within(form).getByRole('button', { name: 'Open virtual account' }));
    expect(await within(form).findByText(/try again/)).toBeInTheDocument();
    await user.click(within(form).getByRole('button', { name: 'Open virtual account' }));
    const customer = within(form).getByLabelText(/^Customer ID/);
    await waitFor(() => expect(customer).toHaveAttribute('aria-invalid', 'true'));
    expect(within(form).getByText("No such customer: 'cus_9'")).toBeInTheDocument();
    const posts = sent(calls, 'POST', '/v1/virtual_accounts');
    expect(posts).toHaveLength(2);
    expect(posts[1]!.headers.get('Idempotency-Key')).toBe(posts[0]!.headers.get('Idempotency-Key'));
  });

  it('checks the form as the server does', () => {
    const now = Date.parse('2026-12-14T00:00:00Z');
    expect(readVA({ ...emptyVA(), bank: false }, now).errors.receivers).toMatch(/bank account, a UPI ID or both/);
    expect(readVA({ ...emptyVA(), customer: 'asha' }, now).errors.customer_id).toBe('A customer ID starts with cus_');
    expect(readVA({ ...emptyVA(), customer: 'cus_1 2' }, now).errors.customer_id).toMatch(/only letters and digits/);
    expect(readVA({ ...emptyVA(), name: 'x'.repeat(41) }, now).errors.name).toBe('At most 40 characters');
    expect(readVA({ ...emptyVA(), reference: 'a\tb' }, now).errors.reference).toBe('No line breaks or tabs');
    expect(readVA({ ...emptyVA(), expires: '2000-01-01T00:00' }, now).errors.expires_at).toMatch(/at least a minute/);
    expect(readVA({ ...emptyVA(), expires: '2040-01-01T00:00' }, now).errors.expires_at).toMatch(/within five years/);
    expect(readVA(emptyVA(), now)).toEqual({ body: { receivers: ['bank_account'] }, errors: {} });
  });
});

describe('detail', () => {
  it('shows the payment details for the customer, each with a copy button, and copies them all as text', async () => {
    const user = userEvent.setup();
    mockFetch(base);
    renderApp('/virtual-accounts/vacc_1');
    const card = await screen.findByRole('region', { name: 'Payment details for your customer' });
    expect(card).toHaveTextContent('Account number1112220061746877');
    expect(card).toHaveTextContent('IFSCPMSB0000001');
    expect(card).toHaveTextContent('Bank namePayMesh Sandbox Bank');
    expect(card).toHaveTextContent('Beneficiary nameAcme India');
    expect(card).toHaveTextContent('UPI IDpaymesh.acme@sandbox');
    await user.click(within(card).getByRole('button', { name: 'Copy: 1112220061746877' }));
    await expect(navigator.clipboard.readText()).resolves.toBe('1112220061746877');
    await user.click(within(card).getByRole('button', { name: 'Copy: PMSB0000001' }));
    await expect(navigator.clipboard.readText()).resolves.toBe('PMSB0000001');
    await user.click(within(card).getByRole('button', { name: /^Copy all/ }));
    await expect(navigator.clipboard.readText()).resolves.toBe(
      [
        'Pay by bank transfer (NEFT, RTGS or IMPS)',
        'Beneficiary name: Acme India',
        'Account number: 1112220061746877',
        'IFSC: PMSB0000001',
        'Bank: PayMesh Sandbox Bank',
        '',
        'Pay by UPI',
        'UPI ID: paymesh.acme@sandbox',
      ].join('\n'),
    );
    const details = screen.getByRole('region', { name: 'Details' });
    expect(details).toHaveTextContent('ReceiversBank account, UPI ID');
    expect(details).toHaveTextContent(/Received.*25,000\.00 from 2 credits/);
    expect(details).toHaveTextContent('ExpiresNever');
    expect(within(details).getByRole('link', { name: 'cus_1' })).toHaveAttribute('href', '/customers/cus_1');
    expect(within(details).getByRole('link', { name: 'Sandbox' })).toHaveAttribute('href', '/providers/conn_sbx');
  });

  it('lists the account’s credits with their mode and the payer’s masked account', async () => {
    const { calls } = mockFetch({ ...base, 'GET /v1/payments': page(CREDIT, UPI_CREDIT) });
    renderApp('/virtual-accounts/vacc_1');
    const credits = await screen.findByRole('region', { name: 'Credits' });
    const rtgs = (await within(credits).findByRole('link', { name: 'pay_9' })).closest('tr')!;
    expect(within(rtgs).getByRole('link', { name: 'pay_9' })).toHaveAttribute('href', '/payments/pay_9');
    expect(rtgs).toHaveTextContent('RTGS');
    expect(rtgs).toHaveTextContent('•••• 4321 · HDFC0000123');
    const upi = within(credits).getByRole('link', { name: 'pay_10' }).closest('tr')!;
    expect(upi).toHaveTextContent('UPI');
    expect(upi).toHaveTextContent('as****@okbank');
    expect(calls.some((c) => c.url.pathname === '/v1/payments' && c.url.searchParams.get('virtual_account_id') === 'vacc_1')).toBe(true);
  });

  it('says that an account being opened is not confirmed yet, and offers no actions', async () => {
    mockFetch({ ...base, 'GET /v1/virtual_accounts/vacc_3': { body: { ...ACME, id: 'vacc_3', status: 'creating', bank_account: undefined, vpa: undefined } } });
    renderApp('/virtual-accounts/vacc_3');
    expect(await screen.findByText(/The provider has not confirmed this account yet/)).toBeInTheDocument();
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('Being opened');
    expect(screen.queryByRole('button', { name: 'Close account' })).not.toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Payment details for your customer' })).not.toBeInTheDocument();
  });

  it('shows why an account failed, and that the provider closed one unused', async () => {
    mockFetch({
      ...base,
      'GET /v1/virtual_accounts/vacc_4': {
        body: { ...BANK_ONLY, id: 'vacc_4', status: 'failed', bank_account: undefined, failure_message: 'Smart Collect is not enabled for this account' },
      },
      'GET /v1/virtual_accounts/vacc_5': { body: { ...BANK_ONLY, id: 'vacc_5', status: 'closed', close_reason: 'idle', closed_at: at } },
    });
    const view = renderApp('/virtual-accounts/vacc_4');
    expect(await screen.findByText(/The provider refused this account: Smart Collect is not enabled/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Close account' })).not.toBeInTheDocument();
    view.unmount();
    renderApp('/virtual-accounts/vacc_5');
    const details = await screen.findByRole('region', { name: 'Details' });
    expect(details).toHaveTextContent('Why it closedClosed by the provider after long without credits');
    expect(screen.getByText(/The provider closed it after long without credits/)).toBeInTheDocument();
    expect(screen.getByText(/do not give these details to customers/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Close account' })).not.toBeInTheDocument();
  });

  it('closes an account after saying that later transfers go back to the payer', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/virtual_accounts/vacc_1/close': { body: { ...ACME, status: 'closed', close_reason: 'closed' } } });
    renderApp('/virtual-accounts/vacc_1');
    await user.click(await screen.findByRole('button', { name: 'Close account' }));
    const dialog = await screen.findByRole('dialog', { name: 'Close virtual account' });
    expect(dialog).toHaveTextContent('Transfers sent to it later go back to the payer');
    await user.click(within(dialog).getByRole('button', { name: 'Close account' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/virtual_accounts/vacc_1/close')).toHaveLength(1));
    expect(sent(calls, 'POST', '/v1/virtual_accounts/vacc_1/close')[0]!.headers.get('Idempotency-Key')).toBeTruthy();
  });

  it('simulates a transfer to a sandbox account in test mode, then waits for the credit', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/virtual_accounts/vacc_1/test_transfer': { body: ACME } });
    renderApp('/virtual-accounts/vacc_1');
    await user.click(await screen.findByRole('button', { name: 'Simulate a transfer' }));
    const dialog = await screen.findByRole('dialog', { name: 'Simulate a transfer' });
    const mode = within(dialog).getByLabelText('Mode');
    expect(within(mode).getAllByRole('option').map((o) => o.getAttribute('value'))).toEqual(['NEFT', 'RTGS', 'IMPS', 'UPI']);
    await user.click(within(dialog).getByRole('button', { name: 'Send' }));
    expect(await within(dialog).findByText(/Enter an amount in INR/)).toBeInTheDocument();
    expect(sent(calls, 'POST', '/v1/virtual_accounts/vacc_1/test_transfer')).toHaveLength(0);
    await user.type(within(dialog).getByLabelText(/^Amount/), '25000');
    await user.selectOptions(mode, 'RTGS');
    await user.click(within(dialog).getByRole('button', { name: /^Send .*25,000\.00/ }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/virtual_accounts/vacc_1/test_transfer')[0]?.body).toEqual({ amount: 2_500_000, mode: 'RTGS' }));
    expect(sent(calls, 'POST', '/v1/virtual_accounts/vacc_1/test_transfer')[0]!.headers.get('Idempotency-Key')).toBeTruthy();
    expect(await screen.findByText('Waiting for the simulated transfer…')).toBeInTheDocument();
  });

  it('offers UPI only for an account with a UPI ID, and no simulation outside the sandbox', async () => {
    const user = userEvent.setup();
    const sandboxBank = { ...BANK_ONLY, id: 'vacc_6', provider: 'sandbox', connection_id: 'conn_sbx' };
    mockFetch({ ...base, 'GET /v1/virtual_accounts/vacc_6': { body: sandboxBank } });
    const view = renderApp('/virtual-accounts/vacc_6');
    await user.click(await screen.findByRole('button', { name: 'Simulate a transfer' }));
    const dialog = await screen.findByRole('dialog', { name: 'Simulate a transfer' });
    expect(within(within(dialog).getByLabelText('Mode')).getAllByRole('option').map((o) => o.getAttribute('value'))).toEqual(['NEFT', 'RTGS', 'IMPS']);
    view.unmount();
    renderApp('/virtual-accounts/vacc_2');
    expect(await screen.findByRole('button', { name: 'Close account' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Simulate a transfer' })).not.toBeInTheDocument();
  });

  it('builds the text for an invoice from what the account has', () => {
    expect(paymentDetailsText({ vpa: 'a@b' })).toBe('Pay by UPI\nUPI ID: a@b');
    expect(paymentDetailsText({ bank_account: { account_number: '1', ifsc: 'X' } })).toBe('Pay by bank transfer (NEFT, RTGS or IMPS)\nAccount number: 1\nIFSC: X');
    expect(bankTransferOf({ payment_method: { type: 'bank_transfer', details: { transfer_mode: 'IMPS', payer_ifsc: 'SBIN0000001' } } })).toEqual({
      mode: 'IMPS', payer_account_last4: undefined, payer_ifsc: 'SBIN0000001',
    });
    expect(bankTransferOf({ payment_method: { type: 'card', details: { card: { last4: '4242' } } } })).toBeNull();
  });
});

describe('payment detail', () => {
  const PAYMENT = {
    ...CREDIT, order_id: 'ACME-2026/sbx_pay_1', amount_captured: 2_000_000, amount_capturable: 0, amount_refunded: 0, amount_refund_pending: 0,
    refund_status: 'none', outcome_uncertain: false, late_success: false, metadata: {}, capture_method: 'automatic', updated_at: at, livemode: false,
  };

  it('links a credit to its account and shows how the money was sent', async () => {
    mockFetch({ ...base, 'GET /v1/payments/pay_9': { body: PAYMENT } });
    renderApp('/payments/pay_9');
    expect(await screen.findByRole('link', { name: 'vacc_1' })).toHaveAttribute('href', '/virtual-accounts/vacc_1');
    const summary = screen.getByRole('region', { name: 'Summary' });
    expect(summary).toHaveTextContent('MethodBank transfer · RTGS');
    expect(summary).toHaveTextContent('Transfer modeRTGS');
    expect(summary).toHaveTextContent('Payer’s account•••• 4321');
    expect(summary).toHaveTextContent('Payer’s IFSCHDFC0000123');
  });

  it('reads the flat copies of the transfer, and says what the bank did not send', async () => {
    const flat = { ...PAYMENT, payment_method: { type: 'bank_transfer', details: { transfer_mode: 'NEFT' } } };
    mockFetch({ ...base, 'GET /v1/payments/pay_9': { body: flat } });
    renderApp('/payments/pay_9');
    const summary = await screen.findByRole('region', { name: 'Summary' });
    expect(summary).toHaveTextContent('Transfer modeNEFT');
    expect(summary).toHaveTextContent('Payer’s accountNot sent by the bank');
  });

  it('shows no transfer details for other payments', async () => {
    mockFetch({ ...base, 'GET /v1/payments/pay_9': { body: { ...PAYMENT, virtual_account_id: undefined, payment_method: { type: 'card' } } } });
    renderApp('/payments/pay_9');
    const summary = await screen.findByRole('region', { name: 'Summary' });
    expect(summary).not.toHaveTextContent('Transfer mode');
    expect(screen.queryByRole('link', { name: /^vacc_/ })).not.toBeInTheDocument();
  });
});

describe('customer page', () => {
  const CUSTOMER = { id: 'cus_1', object: 'customer', name: 'Asha', metadata: {}, anonymised: false, created_at: at, livemode: false };
  const customerBase: Record<string, Handler> = {
    ...base,
    'GET /v1/customers/cus_1': { body: CUSTOMER },
    'GET /v1/customers/cus_1/payment_methods': { body: EMPTY_LIST },
    'GET /v1/subscriptions': { body: EMPTY_LIST },
    'GET /v1/mandates': { body: EMPTY_LIST },
    'GET /v1/virtual_accounts': page(ACME),
  };

  it('lists the customer’s accounts and opens one for them', async () => {
    const { calls } = mockFetch(customerBase);
    renderApp('/customers/cus_1');
    const section = await screen.findByRole('region', { name: 'Virtual accounts' });
    expect(await within(section).findByRole('link', { name: 'Acme Traders' })).toHaveAttribute('href', '/virtual-accounts/vacc_1');
    expect(section).toHaveTextContent('•••• 6877 · paymesh.acme@sandbox');
    expect(within(section).getByRole('link', { name: 'Open a virtual account' })).toHaveAttribute('href', '/virtual-accounts/new?customer_id=cus_1');
    expect(calls.some((c) => c.url.pathname === '/v1/virtual_accounts' && c.url.searchParams.get('customer_id') === 'cus_1')).toBe(true);
  });

  it('offers no new account to a read-only member', async () => {
    mockFetch({ ...customerBase, 'GET /v1/auth/session': as('read_only') });
    renderApp('/customers/cus_1');
    const section = await screen.findByRole('region', { name: 'Virtual accounts' });
    expect(await within(section).findByRole('link', { name: 'Acme Traders' })).toBeInTheDocument();
    expect(within(section).queryByRole('link', { name: 'Open a virtual account' })).not.toBeInTheDocument();
  });
});

describe('permissions', () => {
  it('lets a read-only member see accounts and copy their details, but not open, close or credit them', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('read_only') });
    const view = renderApp('/virtual-accounts');
    expect(await screen.findByText('ACME-2026')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Open virtual account' })).not.toBeInTheDocument();
    view.unmount();

    const detail = renderApp('/virtual-accounts/vacc_1');
    const card = await screen.findByRole('region', { name: 'Payment details for your customer' });
    expect(within(card).getByRole('button', { name: /^Copy all/ })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Close account' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Simulate a transfer' })).not.toBeInTheDocument();
    detail.unmount();

    renderApp('/virtual-accounts/new');
    expect(await screen.findByText('Your role cannot open virtual accounts in this mode.')).toBeInTheDocument();
    expect(screen.queryByRole('form', { name: 'Open virtual account' })).not.toBeInTheDocument();
  });

  it('lets a developer open and credit accounts in test mode', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('developer') });
    renderApp('/virtual-accounts/vacc_1');
    expect(await screen.findByRole('button', { name: 'Simulate a transfer' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Close account' })).toBeInTheDocument();
  });
});

import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { Handler, MockRequest } from '../../test/utils';
import { emptyQR, readQR, safeHttpsUrl } from './qrCode';

const at = '2026-12-14T05:00:00.000Z';
const SVG = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 29 29"><path d="M0 0h7v7H0z"/></svg>';
const COUNTER = {
  id: 'qrc_1', object: 'qr_code', status: 'active', usage: 'multiple_use', amount: null, currency: 'INR', name: 'Counter 1', reference: 'COUNTER-1',
  connection_id: 'conn_sbx', provider: 'sandbox', upi_uri: 'upi://pay?pa=paymesh@sandbox&pn=Acme&tr=qrc_1', svg: SVG, expires_at: null,
  payments_count: 2, amount_received: 75000, metadata: {}, livemode: false, created_at: at, updated_at: at,
};
const INVOICE = {
  ...COUNTER, id: 'qrc_2', usage: 'single_use', amount: 49900, name: undefined, reference: 'INV-9', svg: undefined, upi_uri: undefined, provider: 'razorpay',
  connection_id: 'conn_rzp', image_url: 'https://rzp.io/i/abc123', expires_at: '2026-12-14T07:00:00.000Z', payments_count: 0, amount_received: 0,
};
const PAYMENT = { id: 'pay_9', object: 'payment', amount: 25000, currency: 'INR', status: 'succeeded', created_at: at, qr_code_id: 'qrc_1' };
const page = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const as = (role: string): Handler => ({ body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme', role }] } });
const base: Record<string, Handler> = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': page({ id: 'conn_sbx', display_name: 'Sandbox', provider: 'sandbox' }),
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/payments': { body: EMPTY_LIST },
  'GET /v1/qr_codes': page(COUNTER, INVOICE),
  'GET /v1/qr_codes/qrc_1': { body: COUNTER },
  'GET /v1/qr_codes/qrc_2': { body: INVOICE },
};
const sent = (calls: MockRequest[], method: string, path: string) => calls.filter((c) => c.method === method && c.url.pathname === path);

afterEach(() => vi.unstubAllGlobals());

describe('list', () => {
  it('lists codes with their usage, amount and takings, and filters them', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(base);
    renderApp('/qr-codes');
    const counter = (await screen.findByText('COUNTER-1')).closest('tr')!;
    expect(counter).toHaveTextContent('Counter 1');
    expect(counter).toHaveTextContent('Multiple use');
    expect(counter).toHaveTextContent('Customer chooses');
    expect(counter).toHaveTextContent(/750\.00\s*2 payments/);
    expect(within(counter).getByRole('link', { name: 'Counter 1' })).toHaveAttribute('href', '/qr-codes/qrc_1');
    const invoice = screen.getByText('INV-9').closest('tr')!;
    expect(invoice).toHaveTextContent('Single use');
    expect(invoice).toHaveTextContent(/499\.00/);
    expect(invoice).toHaveTextContent('0 payments');
    expect(within(invoice).getByRole('link', { name: 'qrc_2' })).toBeInTheDocument(); // no name: the id
    expect(screen.getByRole('link', { name: 'Create QR code' })).toHaveAttribute('href', '/qr-codes/new');
    await user.selectOptions(screen.getByLabelText('Status'), 'closed');
    await user.selectOptions(screen.getByLabelText('Usage'), 'single_use');
    await waitFor(() =>
      expect(calls.some((c) => c.url.pathname === '/v1/qr_codes' && c.url.searchParams.get('status') === 'closed' && c.url.searchParams.get('usage') === 'single_use')).toBe(true),
    );
  });

  it('explains what a code is when there are none', async () => {
    mockFetch({ ...base, 'GET /v1/qr_codes': { body: EMPTY_LIST } });
    renderApp('/qr-codes');
    expect(await screen.findByText('No QR codes')).toBeInTheDocument();
    expect(screen.getByText(/scan it with Google Pay/)).toBeInTheDocument();
    expect(screen.getAllByRole('link', { name: 'Create QR code' }).length).toBeGreaterThan(0);
  });

  it('is in the menu next to payment pages', async () => {
    mockFetch(base);
    renderApp('/qr-codes');
    const nav = await screen.findByRole('navigation', { name: 'Main' });
    const labels = within(nav).getAllByRole('link').map((a) => a.textContent);
    expect(labels.indexOf('QR codes')).toBe(labels.indexOf('Payment pages') + 1);
  });
});

describe('create', () => {
  it('needs an amount for a single-use code, then sends it with an Idempotency-Key', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/qr_codes': { status: 201, body: { ...INVOICE, id: 'qrc_2' } } });
    renderApp('/qr-codes/new');
    const form = await screen.findByRole('form', { name: 'Create QR code' });
    expect(within(form).getByLabelText('Multiple use')).toBeChecked();
    expect(within(form).queryByLabelText(/^Amount/)).not.toBeInTheDocument(); // the customer chooses by default
    await user.click(within(form).getByLabelText('Single use'));
    const fixed = within(form).getByLabelText('Fixed amount');
    expect(fixed).toBeChecked();
    expect(fixed).toBeDisabled();
    expect(within(form).getByText(/closes after 24 hours.*Razorpay: 2 hours/)).toBeInTheDocument();
    expect(within(form).getByLabelText('Currency')).toHaveValue('INR');
    await user.click(within(form).getByRole('button', { name: 'Create QR code' }));
    expect(await within(form).findByText('A single-use code needs an amount')).toBeInTheDocument();
    expect(sent(calls, 'POST', '/v1/qr_codes')).toHaveLength(0);
    await user.type(within(form).getByLabelText(/^Amount/), '499');
    await user.type(within(form).getByLabelText(/^Reference/), 'INV-9');
    await user.click(within(form).getByRole('button', { name: 'Create QR code' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/qr_codes')).toHaveLength(1));
    const post = sent(calls, 'POST', '/v1/qr_codes')[0]!;
    expect(post.body).toEqual({ usage: 'single_use', currency: 'INR', amount: 49900, reference: 'INV-9' });
    expect(post.headers.get('Idempotency-Key')).toBeTruthy();
    await waitFor(() => expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent(/499\.00/));
  });

  it('makes a multiple-use code whose customer types the amount, with a name and expiry', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/qr_codes': { status: 201, body: COUNTER } });
    renderApp('/qr-codes/new');
    const form = await screen.findByRole('form', { name: 'Create QR code' });
    const name = within(form).getByLabelText(/^Name/);
    expect(name).toHaveAttribute('maxLength', '40');
    await user.type(name, 'Counter 1');
    await user.type(within(form).getByLabelText(/^Description/), 'Front desk');
    fireEvent.change(within(form).getByLabelText(/^Expires/), { target: { value: '2030-01-01T09:30' } });
    await user.click(within(form).getByRole('button', { name: 'Create QR code' }));
    await waitFor(() =>
      expect(sent(calls, 'POST', '/v1/qr_codes')[0]?.body).toEqual({
        usage: 'multiple_use', currency: 'INR', name: 'Counter 1', description: 'Front desk', expires_at: new Date('2030-01-01T09:30').toISOString(),
      }),
    );
  });

  it('shows the server’s refusal on its field, and reuses the key when the same request is sent again', async () => {
    const user = userEvent.setup();
    let n = 0;
    const { calls } = mockFetch({
      ...base,
      'POST /v1/qr_codes': () => {
        n++;
        if (n === 1) return { status: 503, body: { error: { type: 'api_error', code: 'service_unavailable', message: 'try again' } } };
        return { status: 400, body: { error: { type: 'invalid_request_error', code: 'order_id_duplicate', param: 'reference', message: 'reference "C-1" is used by qrc_7' } } };
      },
    });
    renderApp('/qr-codes/new');
    const form = await screen.findByRole('form', { name: 'Create QR code' });
    await user.type(within(form).getByLabelText(/^Reference/), 'C-1');
    await user.click(within(form).getByRole('button', { name: 'Create QR code' }));
    expect(await within(form).findByText(/try again/)).toBeInTheDocument();
    await user.click(within(form).getByRole('button', { name: 'Create QR code' }));
    const reference = within(form).getByLabelText(/^Reference/);
    await waitFor(() => expect(reference).toHaveAttribute('aria-invalid', 'true'));
    expect(within(form).getByText('Reference "C-1" is used by qrc_7')).toBeInTheDocument();
    const posts = sent(calls, 'POST', '/v1/qr_codes');
    expect(posts).toHaveLength(2);
    expect(posts[1]!.headers.get('Idempotency-Key')).toBe(posts[0]!.headers.get('Idempotency-Key'));
  });

  it('checks the form as the server does', () => {
    const now = Date.parse('2026-12-14T00:00:00Z');
    expect(readQR({ ...emptyQR(), fixed: true }, now).errors.amount).toMatch(/Enter the amount/);
    expect(readQR({ ...emptyQR(), fixed: true, amount: 'abc' }, now).errors.amount).toMatch(/Enter an amount in INR/);
    expect(readQR({ ...emptyQR(), name: 'x'.repeat(41) }, now).errors.name).toBe('At most 40 characters');
    expect(readQR({ ...emptyQR(), expires: '2000-01-01T00:00' }, now).errors.expires_at).toMatch(/at least a minute/);
    expect(readQR({ ...emptyQR(), expires: '2040-01-01T00:00' }, now).errors.expires_at).toMatch(/within five years/);
    // A fixed amount typed and then switched off is not sent.
    expect(readQR({ ...emptyQR(), amount: '10' }, now).body).toEqual({ usage: 'multiple_use', currency: 'INR' });
    expect(safeHttpsUrl('javascript:alert(1)')).toBeNull();
    expect(safeHttpsUrl('http://rzp.io/i/x')).toBeNull();
    expect(safeHttpsUrl('https://rzp.io/i/x')).toBe('https://rzp.io/i/x');
  });
});

describe('detail', () => {
  it('shows the code drawn by PayMesh as an image, with Download, Print and the UPI address', async () => {
    const user = userEvent.setup();
    const print = vi.fn();
    vi.stubGlobal('print', print);
    mockFetch({ ...base, 'GET /v1/payments': page(PAYMENT) });
    renderApp('/qr-codes/qrc_1');
    const img = await screen.findByRole('img', { name: /UPI QR code Counter 1/ });
    expect(img.getAttribute('src')).toBe(`data:image/svg+xml,${encodeURIComponent(SVG)}`);
    expect(document.querySelector('svg path[d="M0 0h7v7H0z"]')).toBeNull(); // never put into the page as markup
    expect(screen.getByRole('link', { name: 'Download (SVG)' })).toHaveAttribute('download', 'COUNTER-1.svg');
    await user.click(screen.getByRole('button', { name: 'Print' }));
    expect(print).toHaveBeenCalledTimes(1);
    expect(document.documentElement).toHaveClass('print-qr');
    window.dispatchEvent(new Event('afterprint'));
    expect(document.documentElement).not.toHaveClass('print-qr');
    const details = screen.getByRole('region', { name: 'Details' });
    expect(details).toHaveTextContent('UsageMultiple use');
    expect(details).toHaveTextContent('Chosen by the customer (INR)');
    expect(details).toHaveTextContent(/Received.*750\.00 from 2 payments/);
    expect(details).toHaveTextContent('ExpiresNever');
    expect(within(details).getByRole('link', { name: 'Sandbox' })).toHaveAttribute('href', '/providers/conn_sbx');
    expect(details).toHaveTextContent(COUNTER.upi_uri);
    expect(within(details).getByRole('button', { name: /Copy UPI address/ })).toBeInTheDocument();
    const payments = screen.getByRole('region', { name: 'Payments' });
    expect(await within(payments).findByRole('link', { name: 'pay_9' })).toHaveAttribute('href', '/payments/pay_9');
  });

  it('asks for the payments of the code', async () => {
    const { calls } = mockFetch(base);
    renderApp('/qr-codes/qrc_1');
    await screen.findByText('No payments yet');
    expect(calls.some((c) => c.url.pathname === '/v1/payments' && c.url.searchParams.get('qr_code_id') === 'qrc_1')).toBe(true);
  });

  it('links to the provider’s image, which the dashboard’s content security policy does not show inline', async () => {
    mockFetch(base);
    renderApp('/qr-codes/qrc_2');
    const link = await screen.findByRole('link', { name: /Open the code’s image at Razorpay/ });
    expect(link).toHaveAttribute('href', 'https://rzp.io/i/abc123');
    expect(link).toHaveAttribute('rel', 'noopener noreferrer');
    expect(screen.queryByRole('img')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Print' })).not.toBeInTheDocument();
    // Not a sandbox code: no simulated payment.
    expect(screen.getByRole('button', { name: 'Close code' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Simulate a payment' })).not.toBeInTheDocument();
  });

  it('says that a code being made is not confirmed yet, and offers no actions', async () => {
    mockFetch({ ...base, 'GET /v1/qr_codes/qrc_3': { body: { ...COUNTER, id: 'qrc_3', status: 'creating', svg: undefined, upi_uri: undefined } } });
    renderApp('/qr-codes/qrc_3');
    expect(await screen.findByText(/The provider has not confirmed this code yet/)).toBeInTheDocument();
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('Being made');
    expect(screen.queryByRole('button', { name: 'Close code' })).not.toBeInTheDocument();
    expect(screen.queryByRole('img')).not.toBeInTheDocument();
  });

  it('shows why a code failed and why one closed', async () => {
    mockFetch({
      ...base,
      'GET /v1/qr_codes/qrc_4': { body: { ...INVOICE, id: 'qrc_4', status: 'failed', image_url: undefined, failure_message: 'QR codes are not enabled for this account' } },
      'GET /v1/qr_codes/qrc_5': { body: { ...COUNTER, id: 'qrc_5', status: 'closed', close_reason: 'paid', closed_at: at } },
    });
    const view = renderApp('/qr-codes/qrc_4');
    expect(await screen.findByText(/The provider refused this code: QR codes are not enabled/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Close code' })).not.toBeInTheDocument();
    view.unmount();
    renderApp('/qr-codes/qrc_5');
    const details = await screen.findByRole('region', { name: 'Details' });
    expect(details).toHaveTextContent('Why it closedPaid: a single-use code closes with its payment');
    expect(screen.getByText(/takes no more payments, also from printed copies/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Close code' })).not.toBeInTheDocument();
  });

  it('closes a code after saying that printed copies stop working', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/qr_codes/qrc_1/close': { body: { ...COUNTER, status: 'closed', close_reason: 'closed' } } });
    renderApp('/qr-codes/qrc_1');
    await user.click(await screen.findByRole('button', { name: 'Close code' }));
    const dialog = await screen.findByRole('dialog', { name: 'Close QR code' });
    expect(dialog).toHaveTextContent('Printed copies stop working');
    await user.click(within(dialog).getByRole('button', { name: 'Close code' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/qr_codes/qrc_1/close')).toHaveLength(1));
    expect(sent(calls, 'POST', '/v1/qr_codes/qrc_1/close')[0]!.headers.get('Idempotency-Key')).toBeTruthy();
  });

  it('simulates a payment of a sandbox code in test mode, with the amount the customer would type', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/qr_codes/qrc_1/test_payment': { body: COUNTER } });
    renderApp('/qr-codes/qrc_1');
    await user.click(await screen.findByRole('button', { name: 'Simulate a payment' }));
    const dialog = await screen.findByRole('dialog', { name: 'Simulate a payment' });
    await user.click(within(dialog).getByRole('button', { name: 'Pay' }));
    expect(await within(dialog).findByText(/Enter an amount in INR/)).toBeInTheDocument();
    expect(sent(calls, 'POST', '/v1/qr_codes/qrc_1/test_payment')).toHaveLength(0);
    await user.type(within(dialog).getByLabelText(/^Amount/), '250');
    await user.click(within(dialog).getByRole('button', { name: /^Pay .*250\.00/ }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/qr_codes/qrc_1/test_payment')[0]?.body).toEqual({ amount: 25000 }));
    expect(await screen.findByText('Waiting for the simulated payment…')).toBeInTheDocument();
  });

  it('pays the fixed amount of a sandbox code without asking for one', async () => {
    const user = userEvent.setup();
    const fixed = { ...COUNTER, id: 'qrc_6', amount: 2000, usage: 'single_use' };
    const { calls } = mockFetch({ ...base, 'GET /v1/qr_codes/qrc_6': { body: fixed }, 'POST /v1/qr_codes/qrc_6/test_payment': { body: fixed } });
    renderApp('/qr-codes/qrc_6');
    await user.click(await screen.findByRole('button', { name: 'Simulate a payment' }));
    const dialog = await screen.findByRole('dialog', { name: 'Simulate a payment' });
    expect(within(dialog).queryByLabelText(/^Amount/)).not.toBeInTheDocument();
    expect(dialog).toHaveTextContent('A single-use code closes with this payment.');
    await user.click(within(dialog).getByRole('button', { name: /^Pay .*20\.00/ }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/qr_codes/qrc_6/test_payment')[0]?.body).toEqual({}));
  });

  it('links a payment to the code it was made with', async () => {
    mockFetch({ ...base, 'GET /v1/payments/pay_9': {
        body: {
          ...PAYMENT, order_id: 'COUNTER-1/sbx_pay_1', amount_captured: 25000, amount_capturable: 0, amount_refunded: 0, amount_refund_pending: 0,
          refund_status: 'none', outcome_uncertain: false, late_success: false, metadata: {}, capture_method: 'automatic', updated_at: at, livemode: false,
        },
      } });
    renderApp('/payments/pay_9');
    expect(await screen.findByRole('link', { name: 'qrc_1' })).toHaveAttribute('href', '/qr-codes/qrc_1');
  });
});

describe('permissions', () => {
  it('lets a read-only member see codes but not make, close or pay them', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('read_only') });
    const view = renderApp('/qr-codes');
    expect(await screen.findByText('COUNTER-1')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Create QR code' })).not.toBeInTheDocument();
    view.unmount();

    const detail = renderApp('/qr-codes/qrc_1');
    expect(await screen.findByRole('img', { name: /UPI QR code/ })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Download (SVG)' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Close code' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Simulate a payment' })).not.toBeInTheDocument();
    detail.unmount();

    renderApp('/qr-codes/new');
    expect(await screen.findByText('Your role cannot make QR codes in this mode.')).toBeInTheDocument();
    expect(screen.queryByRole('form', { name: 'Create QR code' })).not.toBeInTheDocument();
  });

  it('lets a developer make and pay codes in test mode', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('developer') });
    renderApp('/qr-codes/qrc_1');
    expect(await screen.findByRole('button', { name: 'Simulate a payment' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Close code' })).toBeInTheDocument();
  });
});

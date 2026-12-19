import { afterEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { Handler, MockRequest } from '../../test/utils';

// Refunds that take the payment's transfers back (reverse_transfers).
const at = '2026-12-14T05:00:00.000Z';
const SELLER_A = {
  id: 'trcp_A', object: 'transfer_recipient', connection_id: 'conn_sbx', provider_account_id: 'acc_A', name: 'Seller A', status: 'active', metadata: {},
  livemode: false, created_at: at, updated_at: at,
};
const XFR = {
  id: 'xfr_1', object: 'transfer', payment_id: 'pay_1', recipient_id: 'trcp_A', amount: 60_000, currency: 'INR', status: 'processed', amount_reversed: 0,
  on_hold: false, hold_until: null, metadata: {}, livemode: false, created_at: at, processed_at: at,
};
const XFR_2 = { ...XFR, id: 'xfr_2', amount: 20_000 };
const FAILED = { ...XFR, id: 'xfr_5', status: 'failed', failure_message: 'refused' };
const REVERSED = { ...XFR, id: 'xfr_6', status: 'reversed', amount_reversed: 60_000 };
const PAYMENT = {
  id: 'pay_1', object: 'payment', order_id: 'ORDER-1042', amount: 100_000, currency: 'INR', status: 'succeeded', amount_captured: 100_000,
  amount_capturable: 0, amount_refunded: 0, amount_refund_pending: 0, refund_status: 'none', outcome_uncertain: false, late_success: false,
  metadata: {}, capture_method: 'automatic', connection_id: 'conn_sbx', provider: 'sandbox', created_at: at, updated_at: at, livemode: false,
};
const REFUND = {
  id: 'rfd_1', object: 'refund', payment_id: 'pay_1', amount: 50_000, currency: 'INR', status: 'succeeded', provider: 'sandbox', reason: 'requested_by_customer',
  origin: 'merchant', metadata: {}, created_at: at, updated_at: at, livemode: false,
};
const reversal = (id: string, transfer: string, amount: number, extra: object = {}) => ({
  id, object: 'transfer_reversal', transfer_id: transfer, amount, status: 'succeeded', refund_id: 'rfd_1', livemode: false, created_at: at, ...extra,
});
const TR = {
  object: 'refund_transfer_reversal', refund_id: 'rfd_1', payment_id: 'pay_1', status: 'done', reversal_ids: ['xfrv_1', 'xfrv_2'], livemode: false,
  created_at: at, updated_at: at,
};
const page = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const as = (role: string): Handler => ({ body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme', role }] } });
const base: Record<string, Handler> = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': page({ id: 'conn_sbx', display_name: 'Sandbox', provider: 'sandbox' }),
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/transfer_recipients': page(SELLER_A),
  'GET /v1/transfers': page(XFR, XFR_2),
  'GET /v1/payments/pay_1': { body: PAYMENT },
  'GET /v1/payments/pay_1/timeline': { body: { entries: [] } },
  'POST /v1/payments/pay_1/refunds': { status: 201, body: { ...REFUND, amount: 100_000, status: 'processing' } },
  'GET /v1/refunds/rfd_1': { body: REFUND },
  'GET /v1/transfers/xfr_1': { body: XFR },
  'GET /v1/transfers/xfr_1/reversals': page(reversal('xfrv_1', 'xfr_1', 30_000), reversal('xfrv_0', 'xfr_1', 1_000, { refund_id: undefined })),
  'GET /v1/transfers/xfr_2/reversals': page(reversal('xfrv_2', 'xfr_2', 10_000, { status: 'failed', failure_message: 'balance too low' })),
};
const sent = (calls: MockRequest[]) => calls.filter((c) => c.method === 'POST' && c.url.pathname === '/v1/payments/pay_1/refunds');
const takeBack = 'Take the sellers’ shares back';

async function openRefund() {
  const user = userEvent.setup();
  // The payment page loads lazily: slow on a busy machine.
  await user.click(await screen.findByRole('button', { name: 'Refund' }, { timeout: 5000 }));
  return { user, dialog: await screen.findByRole('dialog', { name: 'Refund payment' }) };
}

afterEach(() => vi.unstubAllGlobals());

describe('refund form', { timeout: 15_000 }, () => {
  it('offers to take the sellers’ shares back and sends reverse_transfers', async () => {
    const { calls } = mockFetch(base);
    renderApp('/payments/pay_1');
    const { user, dialog } = await openRefund();
    const box = await within(dialog).findByLabelText(takeBack);
    expect(box).not.toBeChecked();
    expect(dialog).toHaveTextContent('Each recipient gives back their share of this refund once it succeeds.');
    await user.click(box);
    await user.click(within(dialog).getByRole('button', { name: 'Review refund' }));
    const confirm = await screen.findByRole('dialog', { name: 'Confirm refund' });
    expect(confirm).toHaveTextContent('Once the refund succeeds, each recipient gives back their share of it.');
    await user.click(within(confirm).getByRole('button', { name: 'Refund ₹1,000.00' }));
    await waitFor(() => expect(sent(calls)).toHaveLength(1));
    expect(sent(calls)[0]!.body).toEqual({ amount: 100_000, reason: 'requested_by_customer', speed: 'normal', reverse_transfers: true });
  });

  it('does not send reverse_transfers when the box is left alone', async () => {
    const { calls } = mockFetch(base);
    renderApp('/payments/pay_1');
    const { user, dialog } = await openRefund();
    await within(dialog).findByLabelText(takeBack);
    await user.click(within(dialog).getByRole('button', { name: 'Review refund' }));
    const confirm = await screen.findByRole('dialog', { name: 'Confirm refund' });
    expect(confirm).not.toHaveTextContent('gives back');
    await user.click(within(confirm).getByRole('button', { name: 'Refund ₹1,000.00' }));
    await waitFor(() => expect(sent(calls)).toHaveLength(1));
    expect(sent(calls)[0]!.body).not.toHaveProperty('reverse_transfers');
  });

  it('does not offer it when every transfer failed or was reversed', async () => {
    const { calls } = mockFetch({ ...base, 'GET /v1/transfers': page(FAILED, REVERSED) });
    renderApp('/payments/pay_1');
    const { dialog } = await openRefund();
    await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/transfers')).toBe(true));
    expect(await within(dialog).findByLabelText(/^Refund amount/)).toBeInTheDocument();
    expect(within(dialog).queryByLabelText(takeBack)).not.toBeInTheDocument();
  });

  it('does not offer it for a payment without transfers', async () => {
    mockFetch({ ...base, 'GET /v1/transfers': { body: EMPTY_LIST } });
    renderApp('/payments/pay_1');
    expect(await screen.findByText('No transfers')).toBeInTheDocument();
    const { dialog } = await openRefund();
    expect(within(dialog).queryByLabelText(takeBack)).not.toBeInTheDocument();
  });

  it('does not offer it to a member who can refund but not transfer', async () => {
    const { calls } = mockFetch({ ...base, 'GET /v1/auth/session': as('support') });
    renderApp('/payments/pay_1');
    expect(await screen.findByRole('link', { name: 'xfr_1' })).toBeInTheDocument();
    const { user, dialog } = await openRefund();
    expect(within(dialog).queryByLabelText(takeBack)).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Review refund' }));
    await user.click(within(await screen.findByRole('dialog', { name: 'Confirm refund' })).getByRole('button', { name: 'Refund ₹1,000.00' }));
    await waitFor(() => expect(sent(calls)).toHaveLength(1));
    expect(sent(calls)[0]!.body).not.toHaveProperty('reverse_transfers');
  });

  it('shows the server’s refusal', async () => {
    mockFetch({
      ...base,
      'POST /v1/payments/pay_1/refunds': {
        status: 400,
        body: { error: { type: 'invalid_request_error', code: 'parameter_invalid', param: 'reverse_transfers', message: 'the payment has no transfers left to reverse' } },
      },
    });
    renderApp('/payments/pay_1');
    const { user, dialog } = await openRefund();
    await user.click(await within(dialog).findByLabelText(takeBack));
    await user.click(within(dialog).getByRole('button', { name: 'Review refund' }));
    const confirm = await screen.findByRole('dialog', { name: 'Confirm refund' });
    await user.click(within(confirm).getByRole('button', { name: 'Refund ₹1,000.00' }));
    expect(await within(confirm).findByRole('alert')).toHaveTextContent(/no transfers left to reverse/);
  });
});

describe('refund detail', () => {
  it('shows what became of the shares taken back, with each reversal and its transfer', async () => {
    mockFetch({
      ...base,
      'GET /v1/refunds/rfd_1/transfer_reversal': { body: { ...TR, status: 'failed', failure_message: 'xfr_2: balance too low' } },
    });
    renderApp('/refunds/rfd_1');
    const section = await screen.findByRole('region', { name: 'Transfers taken back' });
    expect(section).toHaveTextContent('Failed');
    expect(within(section).getByText(/A share could not be taken back: xfr_2: balance too low/)).toBeInTheDocument();
    const first = (await within(section).findByRole('link', { name: 'xfr_1' })).closest('tr')!;
    expect(first).toHaveTextContent('xfrv_1');
    expect(first).toHaveTextContent('₹300.00');
    expect(first).toHaveTextContent('Succeeded');
    expect(within(first).getByRole('link', { name: 'xfr_1' })).toHaveAttribute('href', '/transfers/xfr_1');
    const second = (await within(section).findByRole('link', { name: 'xfr_2' })).closest('tr')!;
    expect(second).toHaveTextContent('xfrv_2');
    expect(second).toHaveTextContent('balance too low');
    // Only the reversals of this refund.
    expect(section).not.toHaveTextContent('xfrv_0');
  });

  it('says when the refund waits to succeed', async () => {
    mockFetch({
      ...base,
      'GET /v1/refunds/rfd_1': { body: { ...REFUND, status: 'processing' } },
      'GET /v1/refunds/rfd_1/transfer_reversal': { body: { ...TR, status: 'pending', reversal_ids: [] } },
    });
    renderApp('/refunds/rfd_1');
    const section = await screen.findByRole('region', { name: 'Transfers taken back' });
    expect(section).toHaveTextContent('Pending Waits for the refund to succeed. Nothing is taken back before.');
    expect(within(section).queryByRole('table')).not.toBeInTheDocument();
  });

  it('shows nothing for a refund made without taking transfers back (404)', async () => {
    const { calls } = mockFetch(base); // no mock: 404
    renderApp('/refunds/rfd_1');
    expect(await screen.findByRole('region', { name: 'Refund' })).toBeInTheDocument();
    await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/refunds/rfd_1/transfer_reversal')).toBe(true));
    expect(screen.queryByRole('region', { name: 'Transfers taken back' })).not.toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(calls.some((c) => c.url.pathname === '/v1/transfers')).toBe(false);
  });
});

describe('transfer detail', () => {
  it('links a reversal to the refund that made it', async () => {
    mockFetch(base);
    renderApp('/transfers/xfr_1');
    const section = await screen.findByRole('region', { name: 'Reversals' });
    const row = (await within(section).findByText('xfrv_1')).closest('tr')!;
    expect(row).toHaveTextContent('From refund rfd_1');
    expect(within(row).getByRole('link', { name: 'rfd_1' })).toHaveAttribute('href', '/refunds/rfd_1');
    expect((await within(section).findByText('xfrv_0')).closest('tr')).not.toHaveTextContent('From refund');
  });
});

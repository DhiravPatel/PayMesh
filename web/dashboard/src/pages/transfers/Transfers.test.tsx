import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { Handler, MockRequest } from '../../test/utils';
import { isoToLocalInput } from '../../lib/format';
import { emptyRecipient, emptyRow, leftToReverse, leftToTransfer, readRecipient, readRows, rowFieldOf, transferable } from './transfer';

const at = '2026-12-14T05:00:00.000Z';
const SELLER_A = {
  id: 'trcp_A', object: 'transfer_recipient', connection_id: 'conn_sbx', provider_account_id: 'acc_GRWKk7qQsLnDjX', name: 'Seller A', reference: 'seller-a',
  status: 'active', metadata: {}, livemode: false, created_at: at, updated_at: at,
};
const SELLER_B = { ...SELLER_A, id: 'trcp_B', provider_account_id: 'acc_B', name: 'Seller B', reference: undefined };
const OLD = { ...SELLER_A, id: 'trcp_C', provider_account_id: 'acc_C', name: 'Old seller', reference: 'old', status: 'disabled' };
const ELSEWHERE = { ...SELLER_A, id: 'trcp_D', provider_account_id: 'acc_D', name: 'Razorpay seller', reference: 'rzp', connection_id: 'conn_rzp' };
const XFR = {
  id: 'xfr_1', object: 'transfer', payment_id: 'pay_1', recipient_id: 'trcp_A', amount: 60_000, currency: 'INR', status: 'processed', amount_reversed: 0,
  on_hold: false, hold_until: null, settlement_status: 'pending', description: 'Order 1042', metadata: {}, livemode: false, created_at: at, processed_at: at,
};
const HELD = { ...XFR, id: 'xfr_2', recipient_id: 'trcp_B', amount: 30_000, status: 'pending', on_hold: true, hold_until: null, settlement_status: 'on_hold' };
const CREATING = { ...XFR, id: 'xfr_3', amount: 5_000, status: 'creating', settlement_status: undefined, processed_at: undefined };
const PARTLY = { ...XFR, id: 'xfr_4', amount: 20_000, amount_reversed: 5_000, status: 'partially_reversed' };
const FAILED = { ...XFR, id: 'xfr_5', amount: 10_000, status: 'failed', failure_code: 'provider_unconfirmed', failure_message: 'never seen at the provider' };
const PAYMENT = {
  id: 'pay_1', object: 'payment', order_id: 'ORDER-1042', amount: 100_000, currency: 'INR', status: 'succeeded', amount_captured: 100_000,
  amount_capturable: 0, amount_refunded: 0, amount_refund_pending: 0, refund_status: 'none', outcome_uncertain: false, late_success: false,
  metadata: {}, capture_method: 'automatic', connection_id: 'conn_sbx', provider: 'sandbox', created_at: at, updated_at: at, livemode: false,
};
const page = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const as = (role: string): Handler => ({ body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme', role }] } });
const live = () => window.sessionStorage.setItem('paymesh_place', JSON.stringify({ account: 'ten_A', mode: 'live' }));
const reauthRequired = { status: 403, body: { error: { type: 'permission_error', code: 'reauthentication_required', message: 'confirm your password' } } };
const base: Record<string, Handler> = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': page({ id: 'conn_sbx', display_name: 'Sandbox', provider: 'sandbox' }, { id: 'conn_rzp', display_name: 'Razorpay', provider: 'razorpay' }),
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/transfer_recipients': page(SELLER_A, SELLER_B, OLD, ELSEWHERE),
  'GET /v1/transfer_recipients/trcp_A': { body: SELLER_A },
  'GET /v1/transfer_recipients/trcp_C': { body: OLD },
  'GET /v1/transfers': page(XFR, HELD, CREATING, PARTLY),
  'GET /v1/transfers/xfr_1': { body: XFR },
  'GET /v1/transfers/xfr_2': { body: HELD },
  'GET /v1/transfers/xfr_3': { body: CREATING },
  'GET /v1/transfers/xfr_4': { body: PARTLY },
  'GET /v1/transfers/xfr_5': { body: FAILED },
  'GET /v1/transfers/xfr_1/reversals': { body: EMPTY_LIST },
  'GET /v1/transfers/xfr_2/reversals': { body: EMPTY_LIST },
  'GET /v1/transfers/xfr_3/reversals': { body: EMPTY_LIST },
  'GET /v1/transfers/xfr_5/reversals': { body: EMPTY_LIST },
  'GET /v1/transfers/xfr_4/reversals': page(
    { id: 'xfrv_1', object: 'transfer_reversal', transfer_id: 'xfr_4', amount: 5_000, status: 'succeeded', livemode: false, created_at: at },
    { id: 'xfrv_2', object: 'transfer_reversal', transfer_id: 'xfr_4', amount: 3_000, status: 'creating', livemode: false, created_at: at },
    { id: 'xfrv_3', object: 'transfer_reversal', transfer_id: 'xfr_4', amount: 1_000, status: 'failed', failure_message: 'balance too low', livemode: false, created_at: at },
  ),
  'GET /v1/payments/pay_1': { body: PAYMENT },
  'GET /v1/payments/pay_1/timeline': { body: { entries: [] } },
};
/** A datetime-local value some days from now. */
const inDays = (n: number) => isoToLocalInput(new Date(Date.now() + n * 86_400_000).toISOString());
const sent = (calls: MockRequest[], method: string, path: string) => calls.filter((c) => c.method === method && c.url.pathname === path);

afterEach(() => vi.unstubAllGlobals());

describe('transfers list', () => {
  it('lists transfers with their payment, recipient, status, reversed amount and hold, and filters them', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(base);
    renderApp('/transfers');
    const first = (await screen.findByRole('link', { name: 'xfr_1' })).closest('tr')!;
    expect(within(first).getByRole('link', { name: 'xfr_1' })).toHaveAttribute('href', '/transfers/xfr_1');
    expect(within(first).getByRole('link', { name: 'pay_1' })).toHaveAttribute('href', '/payments/pay_1');
    expect(await within(first).findByRole('link', { name: 'Seller A' })).toHaveAttribute('href', '/transfers/recipients/trcp_A');
    expect(first).toHaveTextContent('600.00');
    expect(first).toHaveTextContent('Processed');
    const held = screen.getByRole('link', { name: 'xfr_2' }).closest('tr')!;
    expect(held).toHaveTextContent('Pending');
    expect(held).toHaveTextContent('Until released');
    expect(screen.getByRole('link', { name: 'xfr_3' }).closest('tr')).toHaveTextContent('Being confirmed');
    const partly = screen.getByRole('link', { name: 'xfr_4' }).closest('tr')!;
    expect(partly).toHaveTextContent('Partially reversed');
    expect(partly).toHaveTextContent('50.00');
    expect(screen.getByRole('link', { name: 'Recipients' })).toHaveAttribute('href', '/transfers/recipients');

    await user.selectOptions(screen.getByLabelText('Status'), 'partially_reversed');
    await user.selectOptions(screen.getByLabelText('Recipient'), 'trcp_B');
    await user.type(screen.getByLabelText(/^Payment/), 'pay_7');
    await waitFor(() =>
      expect(
        calls.some(
          (c) =>
            c.url.pathname === '/v1/transfers' &&
            c.url.searchParams.get('status') === 'partially_reversed' &&
            c.url.searchParams.get('recipient_id') === 'trcp_B' &&
            c.url.searchParams.get('payment_id') === 'pay_7',
        ),
      ).toBe(true),
    );
  });

  it('does not send a payment filter that is not a payment ID, and explains transfers when there are none', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'GET /v1/transfers': { body: EMPTY_LIST } });
    renderApp('/transfers');
    expect(await screen.findByText('No transfers')).toBeInTheDocument();
    expect(screen.getByText(/Add the recipients first, then open a succeeded payment/)).toBeInTheDocument();
    await user.type(screen.getByLabelText(/^Payment/), 'order-1');
    expect(await screen.findByText('A payment ID starts with pay_')).toBeInTheDocument();
    expect(calls.some((c) => c.url.pathname === '/v1/transfers' && c.url.searchParams.has('payment_id'))).toBe(false);
  });

  it('is in the menu after Virtual accounts', async () => {
    mockFetch(base);
    renderApp('/transfers');
    const nav = await screen.findByRole('navigation', { name: 'Main' });
    const labels = within(nav).getAllByRole('link').map((a) => a.textContent);
    expect(labels.indexOf('Transfers')).toBe(labels.indexOf('Virtual accounts') + 1);
  });
});

describe('transfer detail', () => {
  it('shows the amounts, hold, settlement, payment and recipient', async () => {
    mockFetch(base);
    renderApp('/transfers/xfr_1');
    const details = await screen.findByRole('region', { name: 'Details' });
    expect(details).toHaveTextContent('Reversed₹0.00');
    expect(details).toHaveTextContent('Kept by the recipient₹600.00');
    expect(details).toHaveTextContent('SettlementPending');
    expect(details).toHaveTextContent('On holdNo');
    expect(details).toHaveTextContent('DescriptionOrder 1042');
    expect(within(details).getByRole('link', { name: 'pay_1' })).toHaveAttribute('href', '/payments/pay_1');
    expect(await within(details).findByRole('link', { name: 'Seller A' })).toHaveAttribute('href', '/transfers/recipients/trcp_A');
    expect(details).toHaveTextContent('acc_GRWKk7qQsLnDjX');
    expect(await screen.findByText('No reversals')).toBeInTheDocument();
  });

  it('says that a transfer being confirmed is never sent twice, and offers no actions', async () => {
    mockFetch(base);
    renderApp('/transfers/xfr_3');
    expect(await screen.findByText(/PayMesh is looking for it at the provider/)).toHaveTextContent('never sends it twice');
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('Being confirmed');
    expect(screen.queryByRole('button', { name: 'Reverse' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Hold' })).not.toBeInTheDocument();
  });

  it('asks to check the provider’s dashboard before transferring again when the provider never confirmed it', async () => {
    mockFetch(base);
    renderApp('/transfers/xfr_5');
    expect(await screen.findByText(/Check the provider’s dashboard before transferring again/)).toBeInTheDocument();
    const details = screen.getByRole('region', { name: 'Details' });
    expect(details).toHaveTextContent('Failure codeprovider_unconfirmed');
    expect(details).toHaveTextContent('Provider’s answernever seen at the provider');
    expect(details).toHaveTextContent('Kept by the recipient₹0.00');
    expect(screen.queryByRole('button', { name: 'Reverse' })).not.toBeInTheDocument();
  });

  it('reverses all that is left by default, after saying that the money is taken back from the recipient', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'POST /v1/transfers/xfr_1/reversals': { status: 201, body: { id: 'xfrv_9', object: 'transfer_reversal', transfer_id: 'xfr_1', amount: 60_000, status: 'succeeded', livemode: false, created_at: at } },
    });
    renderApp('/transfers/xfr_1');
    expect(await screen.findByText(/is left to reverse/)).toHaveTextContent('₹600.00 is left to reverse.');
    await user.click(screen.getByRole('button', { name: 'Reverse' }));
    const dialog = await screen.findByRole('dialog', { name: 'Reverse transfer' });
    expect(dialog).toHaveTextContent('Money is taken back from the recipient’s account');
    expect(within(dialog).getByLabelText(/^Amount/)).toHaveValue('600.00');
    await user.click(within(dialog).getByRole('button', { name: 'Take back ₹600.00' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/transfers/xfr_1/reversals')).toHaveLength(1));
    const post = sent(calls, 'POST', '/v1/transfers/xfr_1/reversals')[0]!;
    expect(post.body).toEqual({ amount: 60_000 });
    expect(post.headers.get('Idempotency-Key')).toBeTruthy();
    expect(await screen.findByText('Money taken back from the recipient.')).toBeInTheDocument();
  });

  it('counts unconfirmed reversals in what is left, and refuses more than that', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(base);
    renderApp('/transfers/xfr_4');
    const reversals = await screen.findByRole('region', { name: 'Reversals' });
    // 200.00 less 50.00 reversed and 30.00 being confirmed.
    expect(await within(reversals).findByText(/is left to reverse/)).toHaveTextContent('₹120.00 is left to reverse.');
    const rows = within(reversals).getAllByRole('row');
    expect(rows[2]).toHaveTextContent('Being confirmed');
    expect(rows[3]).toHaveTextContent('balance too low');
    await user.click(screen.getByRole('button', { name: 'Reverse' }));
    const dialog = await screen.findByRole('dialog', { name: 'Reverse transfer' });
    const amount = within(dialog).getByLabelText(/^Amount/);
    expect(amount).toHaveValue('120.00');
    await user.clear(amount);
    await user.type(amount, '150');
    await user.click(within(dialog).getByRole('button', { name: 'Take back' }));
    expect(await within(dialog).findByText('At most ₹120.00 is left to reverse')).toBeInTheDocument();
    expect(sent(calls, 'POST', '/v1/transfers/xfr_4/reversals')).toHaveLength(0);
  });

  it('holds a transfer until a time, and releases a held one', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'POST /v1/transfers/xfr_1/hold': { body: { ...XFR, on_hold: true, hold_until: '2030-01-01T04:00:00.000Z' } },
      'POST /v1/transfers/xfr_2/release': { body: { ...HELD, on_hold: false } },
    });
    const view = renderApp('/transfers/xfr_1');
    expect(screen.queryByRole('button', { name: 'Release' })).not.toBeInTheDocument();
    await user.click(await screen.findByRole('button', { name: 'Hold' }));
    const dialog = await screen.findByRole('dialog', { name: 'Hold transfer' });
    fireEvent.change(within(dialog).getByLabelText(/^Hold until/), { target: { value: '2000-01-01T09:30' } });
    await user.click(within(dialog).getByRole('button', { name: 'Hold' }));
    expect(await within(dialog).findByText('Choose a time at least a minute from now')).toBeInTheDocument();
    const until = inDays(30);
    fireEvent.change(within(dialog).getByLabelText(/^Hold until/), { target: { value: until } });
    await user.click(within(dialog).getByRole('button', { name: 'Hold' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/transfers/xfr_1/hold')).toHaveLength(1));
    expect(sent(calls, 'POST', '/v1/transfers/xfr_1/hold')[0]!.body).toEqual({ hold_until: new Date(until).toISOString() });
    view.unmount();

    renderApp('/transfers/xfr_2');
    expect(await screen.findByRole('region', { name: 'Details' })).toHaveTextContent('On holdUntil released');
    expect(screen.queryByRole('button', { name: 'Hold' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Reverse' })).not.toBeInTheDocument(); // pending: not yet reversible
    await user.click(screen.getByRole('button', { name: 'Release' }));
    const confirm = await screen.findByRole('dialog', { name: 'Release transfer' });
    expect(confirm).toHaveTextContent('Their settlement schedule still applies');
    await user.click(within(confirm).getByRole('button', { name: 'Release' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/transfers/xfr_2/release')).toHaveLength(1));
    expect(sent(calls, 'POST', '/v1/transfers/xfr_2/release')[0]!.headers.get('Idempotency-Key')).toBeTruthy();
  });

  it('holds until released when no time is given, and shows the provider’s refusal', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'POST /v1/transfers/xfr_1/hold': { status: 409, body: { error: { type: 'invalid_request_error', code: 'invalid_state_transition', message: "the connection's provider does not hold transfers" } } },
    });
    renderApp('/transfers/xfr_1');
    await user.click(await screen.findByRole('button', { name: 'Hold' }));
    const dialog = await screen.findByRole('dialog', { name: 'Hold transfer' });
    await user.click(within(dialog).getByRole('button', { name: 'Hold' }));
    expect(await within(dialog).findByText(/does not hold transfers/)).toBeInTheDocument();
    expect(sent(calls, 'POST', '/v1/transfers/xfr_1/hold')[0]!.body).toEqual({});
  });
});

describe('recipients', () => {
  it('lists recipients with their provider account, status and connection', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(base);
    renderApp('/transfers/recipients');
    const a = (await screen.findByRole('link', { name: 'Seller A' })).closest('tr')!;
    expect(within(a).getByRole('link', { name: 'Seller A' })).toHaveAttribute('href', '/transfers/recipients/trcp_A');
    expect(a).toHaveTextContent('seller-a');
    expect(a).toHaveTextContent('acc_GRWKk7qQsLnDjX');
    expect(a).toHaveTextContent('Active');
    expect(await within(a).findByText('Sandbox')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Old seller' }).closest('tr')).toHaveTextContent('Disabled');
    expect(screen.getByRole('link', { name: 'Add recipient' })).toHaveAttribute('href', '/transfers/recipients/new');
    await user.selectOptions(screen.getByLabelText('Status'), 'disabled');
    await user.type(screen.getByLabelText(/^Reference/), 'old');
    await waitFor(() =>
      expect(
        calls.some((c) => c.url.pathname === '/v1/transfer_recipients' && c.url.searchParams.get('status') === 'disabled' && c.url.searchParams.get('reference') === 'old'),
      ).toBe(true),
    );
  });

  it('adds a recipient with an Idempotency-Key and opens it', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/transfer_recipients': { status: 201, body: SELLER_A }, 'GET /v1/transfers': { body: EMPTY_LIST } });
    renderApp('/transfers/recipients/new');
    const form = await screen.findByRole('form', { name: 'Add recipient' });
    await user.click(within(form).getByRole('button', { name: 'Add recipient' }));
    expect(await within(form).findByText('Enter the provider’s account ID')).toBeInTheDocument();
    expect(within(form).getByText('Required')).toBeInTheDocument();
    expect(sent(calls, 'POST', '/v1/transfer_recipients')).toHaveLength(0);
    await user.type(within(form).getByLabelText(/^Provider account ID/), 'acc_GRWKk7qQsLnDjX');
    await user.type(within(form).getByLabelText(/^Name/), 'Seller A');
    await user.type(within(form).getByLabelText(/^Reference/), 'seller-a');
    await waitFor(() => expect(within(within(form).getByLabelText(/^Connection/)).getAllByRole('option')).toHaveLength(3));
    await user.selectOptions(within(form).getByLabelText(/^Connection/), 'conn_sbx');
    await user.click(within(form).getByRole('button', { name: 'Add recipient' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/transfer_recipients')).toHaveLength(1));
    const post = sent(calls, 'POST', '/v1/transfer_recipients')[0]!;
    expect(post.body).toEqual({ provider_account_id: 'acc_GRWKk7qQsLnDjX', name: 'Seller A', reference: 'seller-a', connection_id: 'conn_sbx' });
    expect(post.headers.get('Idempotency-Key')).toBeTruthy();
    await waitFor(() => expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('Seller A'));
  });

  it('shows the server’s refusal on its field', async () => {
    const user = userEvent.setup();
    mockFetch({
      ...base,
      'POST /v1/transfer_recipients': {
        status: 409,
        body: { error: { type: 'invalid_request_error', code: 'order_id_duplicate', param: 'provider_account_id', message: 'the account is a recipient already, or the reference is taken' } },
      },
    });
    renderApp('/transfers/recipients/new');
    const form = await screen.findByRole('form', { name: 'Add recipient' });
    await user.type(within(form).getByLabelText(/^Provider account ID/), 'acc_GRWKk7qQsLnDjX');
    await user.type(within(form).getByLabelText(/^Name/), 'Seller A');
    await user.click(within(form).getByRole('button', { name: 'Add recipient' }));
    const account = within(form).getByLabelText(/^Provider account ID/);
    await waitFor(() => expect(account).toHaveAttribute('aria-invalid', 'true'));
    expect(within(form).getByText('The account is a recipient already, or the reference is taken')).toBeInTheDocument();
  });

  it('asks for the password again in live mode, then adds the recipient with the same key', async () => {
    live();
    const user = userEvent.setup();
    let tries = 0;
    const { calls } = mockFetch({
      ...base,
      'POST /v1/transfer_recipients': () => (++tries === 1 ? reauthRequired : { status: 201, body: { ...SELLER_A, livemode: true } }),
      'POST /v1/auth/reauth': { body: {} },
      'GET /v1/transfers': { body: EMPTY_LIST },
    });
    renderApp('/transfers/recipients/new');
    const form = await screen.findByRole('form', { name: 'Add recipient' });
    expect(within(form).getByText(/in live mode you confirm your password/)).toBeInTheDocument();
    await user.type(within(form).getByLabelText(/^Provider account ID/), 'acc_GRWKk7qQsLnDjX');
    await user.type(within(form).getByLabelText(/^Name/), 'Seller A');
    await user.click(within(form).getByRole('button', { name: 'Add recipient' }));
    const again = await screen.findByRole('dialog', { name: "Confirm it's you" });
    await user.type(within(again).getByLabelText(/^Password/), 'secret');
    await user.click(within(again).getByRole('button', { name: 'Confirm and continue' }));
    await waitFor(() => expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('Seller A'));
    const posts = sent(calls, 'POST', '/v1/transfer_recipients');
    expect(posts).toHaveLength(2);
    expect(posts[1]!.headers.get('Idempotency-Key')).toBe(posts[0]!.headers.get('Idempotency-Key'));
    expect(sent(calls, 'POST', '/v1/auth/reauth')[0]!.body).toEqual({ password: 'secret' });
  });

  it('shows a recipient with its transfers, renames it and disables it', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'PATCH /v1/transfer_recipients/trcp_A': (req) => ({ body: { ...SELLER_A, ...(req.body as object) } }),
    });
    renderApp('/transfers/recipients/trcp_A');
    const details = await screen.findByRole('region', { name: 'Details' });
    expect(details).toHaveTextContent('Provider accountacc_GRWKk7qQsLnDjX');
    expect(details).toHaveTextContent('Referenceseller-a');
    expect(await within(details).findByRole('link', { name: 'Sandbox' })).toHaveAttribute('href', '/providers/conn_sbx');
    const list = screen.getByRole('region', { name: 'Transfers' });
    expect(await within(list).findByRole('link', { name: 'xfr_1' })).toBeInTheDocument();
    expect(calls.some((c) => c.url.pathname === '/v1/transfers' && c.url.searchParams.get('recipient_id') === 'trcp_A')).toBe(true);

    await user.click(screen.getByRole('button', { name: 'Rename' }));
    const rename = await screen.findByRole('dialog', { name: 'Rename recipient' });
    const name = within(rename).getByLabelText(/^Name/);
    await user.clear(name);
    await user.click(within(rename).getByRole('button', { name: 'Save' }));
    expect(await within(rename).findByText('Required')).toBeInTheDocument();
    await user.type(name, 'Seller A (Mumbai)');
    await user.click(within(rename).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(sent(calls, 'PATCH', '/v1/transfer_recipients/trcp_A')[0]?.body).toEqual({ name: 'Seller A (Mumbai)' }));

    await user.click(screen.getByRole('button', { name: 'Disable' }));
    const confirm = await screen.findByRole('dialog', { name: 'Disable recipient' });
    expect(confirm).toHaveTextContent('No new transfers can be sent to Seller A');
    await user.click(within(confirm).getByRole('button', { name: 'Disable' }));
    await waitFor(() => expect(sent(calls, 'PATCH', '/v1/transfer_recipients/trcp_A')).toHaveLength(2));
    const patch = sent(calls, 'PATCH', '/v1/transfer_recipients/trcp_A')[1]!;
    expect(patch.body).toEqual({ status: 'disabled' });
    expect(patch.headers.get('Idempotency-Key')).toBeTruthy();
  });

  it('enables a disabled recipient in live mode after the password', async () => {
    live();
    const user = userEvent.setup();
    let tries = 0;
    const { calls } = mockFetch({
      ...base,
      'PATCH /v1/transfer_recipients/trcp_C': () => (++tries === 1 ? reauthRequired : { body: { ...OLD, status: 'active' } }),
      'POST /v1/auth/reauth': { body: {} },
    });
    renderApp('/transfers/recipients/trcp_C');
    expect(await screen.findByText(/This recipient is disabled/)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Enable' }));
    const confirm = await screen.findByRole('dialog', { name: 'Enable recipient' });
    expect(confirm).toHaveTextContent('In live mode you confirm your password first.');
    await user.click(within(confirm).getByRole('button', { name: 'Enable' }));
    const again = await screen.findByRole('dialog', { name: "Confirm it's you" });
    await user.type(within(again).getByLabelText(/^Password/), 'secret');
    await user.click(within(again).getByRole('button', { name: 'Confirm and continue' }));
    await waitFor(() => expect(sent(calls, 'PATCH', '/v1/transfer_recipients/trcp_C')).toHaveLength(2));
    const [first, second] = sent(calls, 'PATCH', '/v1/transfer_recipients/trcp_C');
    expect(second!.body).toEqual({ status: 'active' });
    expect(second!.headers.get('Idempotency-Key')).toBe(first!.headers.get('Idempotency-Key'));
    expect(await screen.findByText('Recipient enabled.')).toBeInTheDocument();
  });
});

describe('payment detail', () => {
  // 1,000.00 captured: 600.00 processed, 300.00 pending, 200.00 of which 50.00 reversed, and a failed 100.00 that does not count.
  const paymentBase: Record<string, Handler> = { ...base, 'GET /v1/transfers': page(XFR, HELD, PARTLY, FAILED) };
  const noRoom = { ...paymentBase, 'GET /v1/transfers': page({ ...XFR, amount: 30_000 }, { ...FAILED, amount: 60_000 }) }; // 700.00 left

  it('lists the payment’s transfers and what is left to transfer', async () => {
    const { calls } = mockFetch({ ...paymentBase, 'GET /v1/transfers': page({ ...XFR, amount: 30_000 }, PARTLY, FAILED) });
    renderApp('/payments/pay_1');
    const section = await screen.findByRole('region', { name: 'Transfers' });
    // 1,000.00 − 300.00 − (200.00 − 50.00) = 550.00; the failed transfer does not count.
    expect(await within(section).findByText(/is left to transfer/)).toHaveTextContent('₹550.00 of the captured ₹1,000.00 is left to transfer.');
    expect(within(section).getByRole('link', { name: 'xfr_4' })).toHaveAttribute('href', '/transfers/xfr_4');
    expect(within(section).queryByRole('link', { name: 'pay_1' })).not.toBeInTheDocument();
    expect(calls.some((c) => c.url.pathname === '/v1/transfers' && c.url.searchParams.get('payment_id') === 'pay_1')).toBe(true);
  });

  it('offers no transfer when nothing is left', async () => {
    mockFetch(paymentBase); // 1,000.00 − 600.00 − 300.00 − 150.00 < 0
    renderApp('/payments/pay_1');
    const section = await screen.findByRole('region', { name: 'Transfers' });
    expect(await within(section).findByText(/is left to transfer/)).toHaveTextContent('₹0.00 of the captured');
    expect(within(section).queryByRole('button', { name: 'Transfer' })).not.toBeInTheDocument();
  });

  it('splits the payment among active recipients of its connection, at most what is left', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...noRoom,
      'POST /v1/payments/pay_1/transfers': { status: 201, body: { ...EMPTY_LIST, data: [{ ...XFR, id: 'xfr_8', amount: 40_000 }, { ...HELD, id: 'xfr_9', amount: 20_000, status: 'creating' }] } },
    });
    renderApp('/payments/pay_1');
    const section = await screen.findByRole('region', { name: 'Transfers' });
    expect(await within(section).findByText(/is left to transfer/)).toHaveTextContent('₹700.00 of the captured ₹1,000.00');
    await user.click(within(section).getByRole('button', { name: 'Transfer' }));
    const form = await within(section).findByRole('form', { name: 'Transfer this payment' });
    const row1 = within(form).getByRole('group', { name: 'Transfer 1' });
    const picker = within(row1).getByLabelText(/^Recipient/);
    // Not the disabled recipient, nor one of another connection.
    expect(within(picker).getAllByRole('option').map((o) => o.textContent)).toEqual(['Choose a recipient', 'Seller A (seller-a)', 'Seller B']);
    await user.selectOptions(picker, 'trcp_A');
    await user.type(within(row1).getByLabelText(/^Amount/), '500');
    await user.click(within(form).getByRole('button', { name: 'Add another transfer' }));
    const row2 = within(form).getByRole('group', { name: 'Transfer 2' });
    await user.selectOptions(within(row2).getByLabelText(/^Recipient/), 'trcp_B');
    await user.type(within(row2).getByLabelText(/^Amount/), '300');
    expect(within(row2).getByLabelText(/^Hold until/)).toBeDisabled();
    await user.click(within(row2).getByLabelText('On hold'));
    const until = inDays(10);
    fireEvent.change(within(row2).getByLabelText(/^Hold until/), { target: { value: until } });
    await user.type(within(row2).getByLabelText(/^Description/), 'Held until delivery');
    // 800.00 is more than the 700.00 left.
    await user.click(within(form).getByRole('button', { name: 'Transfer' }));
    expect(await within(form).findByText('The transfers come to ₹800.00, but only ₹700.00 is left to transfer.')).toBeInTheDocument();
    expect(sent(calls, 'POST', '/v1/payments/pay_1/transfers')).toHaveLength(0);
    const amount1 = within(row1).getByLabelText(/^Amount/);
    await user.clear(amount1);
    await user.type(amount1, '300');
    expect(form).toHaveTextContent('These transfers: ₹600.00 of the ₹700.00 left; ₹100.00 stays with you.');
    await user.click(within(form).getByRole('button', { name: 'Transfer ₹600.00' }));
    await waitFor(() => expect(sent(calls, 'POST', '/v1/payments/pay_1/transfers')).toHaveLength(1));
    const post = sent(calls, 'POST', '/v1/payments/pay_1/transfers')[0]!;
    expect(post.body).toEqual({
      transfers: [
        { recipient_id: 'trcp_A', amount: 30_000 },
        { recipient_id: 'trcp_B', amount: 30_000, on_hold: true, hold_until: new Date(until).toISOString(), description: 'Held until delivery' },
      ],
    });
    expect(post.headers.get('Idempotency-Key')).toBeTruthy();
    expect(await screen.findByText(/2 transfers sent\. The provider has not confirmed 1 yet/)).toBeInTheDocument();
    await waitFor(() => expect(within(section).queryByRole('form', { name: 'Transfer this payment' })).not.toBeInTheDocument());
  });

  it('shows the server’s refusal on the row and field it is about', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...noRoom,
      'POST /v1/payments/pay_1/transfers': {
        status: 400,
        body: { error: { type: 'invalid_request_error', code: 'invalid_request', param: 'transfers[1].recipient_id', message: 'the recipient is disabled' } },
      },
    });
    renderApp('/payments/pay_1');
    const section = await screen.findByRole('region', { name: 'Transfers' });
    await user.click(await within(section).findByRole('button', { name: 'Transfer' }));
    const form = await within(section).findByRole('form', { name: 'Transfer this payment' });
    const row1 = within(form).getByRole('group', { name: 'Transfer 1' });
    await user.click(within(form).getByRole('button', { name: 'Transfer' }));
    expect(await within(row1).findByText('Choose who receives this transfer')).toBeInTheDocument();
    expect(within(row1).getByText('Enter an amount')).toBeInTheDocument();
    await user.selectOptions(within(row1).getByLabelText(/^Recipient/), 'trcp_A');
    await user.type(within(row1).getByLabelText(/^Amount/), '100');
    await user.click(within(form).getByRole('button', { name: 'Add another transfer' }));
    const row2 = within(form).getByRole('group', { name: 'Transfer 2' });
    await user.selectOptions(within(row2).getByLabelText(/^Recipient/), 'trcp_B');
    await user.type(within(row2).getByLabelText(/^Amount/), '100');
    await user.click(within(form).getByRole('button', { name: 'Transfer ₹200.00' }));
    const picker2 = within(row2).getByLabelText(/^Recipient/);
    await waitFor(() => expect(picker2).toHaveAttribute('aria-invalid', 'true'));
    expect(within(row2).getByText('The recipient is disabled')).toBeInTheDocument();
    expect(within(row1).getByLabelText(/^Recipient/)).not.toHaveAttribute('aria-invalid');
    expect(within(form).getByText(/Nothing was transferred\. One field has a problem/)).toBeInTheDocument();
    expect(sent(calls, 'POST', '/v1/payments/pay_1/transfers')).toHaveLength(1);
    // Removing a row drops the refusal.
    await user.click(within(form).getByRole('button', { name: 'Remove transfer 2' }));
    expect(within(form).queryByText('The recipient is disabled')).not.toBeInTheDocument();
    expect(within(form).queryByRole('group', { name: 'Transfer 2' })).not.toBeInTheDocument();
  });

  it('takes at most 10 transfers at once', async () => {
    const user = userEvent.setup();
    mockFetch(noRoom);
    renderApp('/payments/pay_1');
    const section = await screen.findByRole('region', { name: 'Transfers' });
    await user.click(await within(section).findByRole('button', { name: 'Transfer' }));
    const form = await within(section).findByRole('form', { name: 'Transfer this payment' });
    const add = within(form).getByRole('button', { name: 'Add another transfer' });
    for (let i = 0; i < 9; i++) await user.click(add);
    expect(within(form).getAllByRole('group', { name: /^Transfer \d+$/ })).toHaveLength(10);
    expect(add).toBeDisabled();
    expect(form).toHaveTextContent('At most 10 at once.');
  });

  it('says when no recipient can receive the payment', async () => {
    const user = userEvent.setup();
    mockFetch({ ...noRoom, 'GET /v1/transfer_recipients': page(OLD, ELSEWHERE) });
    renderApp('/payments/pay_1');
    const section = await screen.findByRole('region', { name: 'Transfers' });
    await user.click(await within(section).findByRole('button', { name: 'Transfer' }));
    expect(await within(section).findByText(/No active recipient belongs to the connection that captured this payment/)).toBeInTheDocument();
    expect(within(section).getByRole('link', { name: 'Add a recipient' })).toHaveAttribute('href', '/transfers/recipients/new');
  });

  it('offers no transfer for a payment with refunds', async () => {
    mockFetch({ ...noRoom, 'GET /v1/payments/pay_1': { body: { ...PAYMENT, amount_refunded: 10_000, refund_status: 'partial' } } });
    renderApp('/payments/pay_1');
    const section = await screen.findByRole('region', { name: 'Transfers' });
    expect(await within(section).findByText(/This payment has refunds, so it cannot be transferred/)).toBeInTheDocument();
    expect(within(section).queryByRole('button', { name: 'Transfer' })).not.toBeInTheDocument();
  });

  it('shows no transfers for a payment that was not captured', async () => {
    const { calls } = mockFetch({ ...noRoom, 'GET /v1/payments/pay_1': { body: { ...PAYMENT, status: 'failed', amount_captured: 0 } } });
    renderApp('/payments/pay_1');
    await screen.findByRole('region', { name: 'Summary' });
    expect(screen.queryByRole('region', { name: 'Transfers' })).not.toBeInTheDocument();
    expect(calls.some((c) => c.url.pathname === '/v1/transfers')).toBe(false);
  });
});

describe('permissions', () => {
  it('lets a read-only member see transfers and recipients, but change nothing', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('read_only') });
    const list = renderApp('/transfers/recipients');
    expect(await screen.findByRole('link', { name: 'Seller A' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Add recipient' })).not.toBeInTheDocument();
    list.unmount();

    const recipient = renderApp('/transfers/recipients/trcp_A');
    expect(await screen.findByRole('region', { name: 'Details' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Disable' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Rename' })).not.toBeInTheDocument();
    recipient.unmount();

    const transfer = renderApp('/transfers/xfr_1');
    expect(await screen.findByRole('region', { name: 'Reversals' })).toBeInTheDocument();
    expect(await screen.findByText('No reversals')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Reverse' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Hold' })).not.toBeInTheDocument();
    transfer.unmount();

    const payment = renderApp('/payments/pay_1');
    const section = await screen.findByRole('region', { name: 'Transfers' });
    expect(await within(section).findByRole('link', { name: 'xfr_1' })).toBeInTheDocument();
    expect(within(section).queryByRole('button', { name: 'Transfer' })).not.toBeInTheDocument();
    payment.unmount();

    renderApp('/transfers/recipients/new');
    expect(await screen.findByText(/Your role cannot add recipients in this mode/)).toBeInTheDocument();
    expect(screen.queryByRole('form', { name: 'Add recipient' })).not.toBeInTheDocument();
  });

  it('lets finance transfer, reverse and hold, but not add or change recipients', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('finance'), 'GET /v1/transfers': page({ ...XFR, amount: 10_000 }) });
    const transfer = renderApp('/transfers/xfr_1');
    expect(await screen.findByRole('button', { name: 'Reverse' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Hold' })).toBeInTheDocument();
    transfer.unmount();

    const payment = renderApp('/payments/pay_1');
    const section = await screen.findByRole('region', { name: 'Transfers' });
    expect(await within(section).findByRole('button', { name: 'Transfer' })).toBeInTheDocument();
    payment.unmount();

    const recipients = renderApp('/transfers/recipients');
    expect(await screen.findByRole('link', { name: 'Seller A' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Add recipient' })).not.toBeInTheDocument();
    recipients.unmount();

    renderApp('/transfers/recipients/trcp_A');
    expect(await screen.findByRole('region', { name: 'Details' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Disable' })).not.toBeInTheDocument();
  });

  it('lets a developer add recipients and transfer in test mode only', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('developer') });
    const test = renderApp('/transfers/recipients');
    expect(await screen.findByRole('link', { name: 'Add recipient' })).toBeInTheDocument();
    test.unmount();
    const detail = renderApp('/transfers/xfr_1');
    expect(await screen.findByRole('button', { name: 'Reverse' })).toBeInTheDocument();
    detail.unmount();

  });

  it('lets a developer neither add recipients nor transfer in live mode', async () => {
    live();
    mockFetch({ ...base, 'GET /v1/auth/session': as('developer') });
    const liveList = renderApp('/transfers/recipients');
    expect(await screen.findByRole('link', { name: 'Seller A' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Add recipient' })).not.toBeInTheDocument();
    liveList.unmount();
    renderApp('/transfers/xfr_1');
    expect(await screen.findByRole('region', { name: 'Details' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Reverse' })).not.toBeInTheDocument();
  });
});

describe('rules', () => {
  it('computes what is left to transfer and to reverse as the server does', () => {
    const p = { amount_captured: 100_000 };
    expect(leftToTransfer(p, [])).toBe(100_000);
    expect(leftToTransfer(p, [XFR, { ...FAILED, amount: 90_000 }])).toBe(40_000);
    expect(leftToTransfer(p, [XFR, PARTLY])).toBe(25_000);
    expect(leftToTransfer(p, [XFR, HELD, PARTLY])).toBe(0);
    expect(leftToReverse(PARTLY, [{ amount: 3_000, status: 'creating' }, { amount: 1_000, status: 'failed' }])).toBe(12_000);
    expect(transferable(PAYMENT)).toBe(true);
    expect(transferable({ ...PAYMENT, amount_refund_pending: 1 })).toBe(false);
    expect(transferable({ ...PAYMENT, status: 'authorized' })).toBe(false);
  });

  it('checks the rows and the recipient as the server does', () => {
    const now = Date.parse('2026-12-14T00:00:00Z');
    const row = { ...emptyRow(), recipient: 'trcp_A', amount: '10' };
    expect(readRows([row], 'INR', 1000, now)).toEqual({ body: [{ recipient_id: 'trcp_A', amount: 1000 }], errors: [{}], total: 1000, overLeft: false });
    expect(readRows([row, row], 'INR', 1000, now).overLeft).toBe(true);
    expect(readRows([{ ...row, amount: '1.234' }], 'INR', 1000, now).errors[0]!.amount).toBe('Enter an amount in INR');
    expect(readRows([{ ...row, onHold: true, holdUntil: '2028-01-01T00:00' }], 'INR', 1000, now).errors[0]!.hold_until).toBe('Choose a time within a year');
    expect(readRows([{ ...row, description: 'a\nb' }], 'INR', 1000, now).errors[0]!.description).toBe('No line breaks or tabs');
    // A hold time is sent only with on_hold.
    expect(readRows([{ ...row, holdUntil: '2027-01-01T00:00' }], 'INR', 1000, now).body[0]).toEqual({ recipient_id: 'trcp_A', amount: 1000 });
    expect(rowFieldOf('transfers[3].amount')).toEqual({ row: 3, field: 'amount' });
    expect(rowFieldOf('transfers')).toBeNull();
    expect(readRecipient({ ...emptyRecipient(), providerAccountId: 'ac', name: 'A' }).errors.provider_account_id).toMatch(/3 to 64 letters/);
    expect(readRecipient({ ...emptyRecipient(), providerAccountId: 'acc 1', name: 'A' }).errors.provider_account_id).toMatch(/3 to 64 letters/);
    expect(readRecipient({ ...emptyRecipient(), providerAccountId: 'acc_1', name: 'x'.repeat(101) }).errors.name).toBe('At most 100 characters');
    expect(readRecipient({ ...emptyRecipient(), providerAccountId: ' acc_1 ', name: ' A ' })).toEqual({ body: { provider_account_id: 'acc_1', name: 'A' }, errors: {} });
  });
});

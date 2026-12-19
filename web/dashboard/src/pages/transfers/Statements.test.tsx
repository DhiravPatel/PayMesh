import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { Handler } from '../../test/utils';
import { monthDays, periodFrom } from './period';

const at = '2026-11-14T05:00:00.000Z';
const SELLER = {
  id: 'trcp_A', object: 'transfer_recipient', connection_id: 'conn_sbx', provider_account_id: 'acc_A', name: 'Seller A', reference: 'seller-a',
  status: 'active', metadata: {}, livemode: false, created_at: at, updated_at: at,
};
const TOTAL = {
  id: 'trcp_A:INR', object: 'transfer_total', recipient_id: 'trcp_A', recipient_name: 'Seller A', recipient_reference: 'seller-a', currency: 'INR',
  transferred: 60_000, transfer_count: 1, reversed: 15_000, reversal_count: 1, net: 45_000, livemode: false,
};
const SUM = { ...TOTAL, id: 'INR', recipient_id: undefined, recipient_name: undefined, recipient_reference: undefined, transferred: 90_000, net: 75_000 };
const SENT = {
  id: 'xfe_1', object: 'transfer_entry', type: 'transfer', recipient_id: 'trcp_A', transfer_id: 'xfr_1', payment_id: 'pay_1', order_id: 'ORDER-1', amount: 60_000,
  currency: 'INR', description: '=Lamp', livemode: false, created_at: at,
};
const TAKEN = { ...SENT, id: 'xfe_2', type: 'reversal', reversal_id: 'xfrv_1', refund_id: 'rfd_1', amount: -15_000 };
const page = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const base: Record<string, Handler> = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': page({ id: 'conn_sbx', display_name: 'Sandbox', provider: 'sandbox' }),
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/transfer_recipients': page(SELLER),
  'GET /v1/transfer_recipients/trcp_A': { body: SELLER },
  'GET /v1/transfers': { body: EMPTY_LIST },
  'GET /v1/transfer_totals': (r) => page(r.url.searchParams.get('group_by') === 'currency' ? SUM : TOTAL),
  'GET /v1/transfer_entries': page(TAKEN, SENT),
};

afterEach(() => vi.unstubAllGlobals());

it('reads months and periods', () => {
  expect(monthDays('this_month', '2024-02-10')).toEqual({ from: '2024-02-01', to: '2024-02-29' });
  expect(monthDays('last_month', '2026-01-31')).toEqual({ from: '2025-12-01', to: '2025-12-31' });
  expect(periodFrom(new URLSearchParams(), '2026-12-19').key).toBe('this_month');
  expect(periodFrom(new URLSearchParams('from=2026-11-01&to=2026-11-30'), '2026-12-19').key).toBe('last_month');
  expect(periodFrom(new URLSearchParams('from=2026-11-02&to=2026-11-30'), '2026-12-19')).toEqual({ key: 'custom', from: '2026-11-02', to: '2026-11-30' });
});

describe('statements', () => {
  it('shows what each recipient received, for whole days of the account', async () => {
    const { calls } = mockFetch(base);
    renderApp('/transfers/statements?from=2026-10-01&to=2026-10-31');
    const link = await screen.findByRole('link', { name: 'Seller A' });
    expect(link).toHaveAttribute('href', '/transfers/recipients/trcp_A?from=2026-10-01&to=2026-10-31');
    expect(link.closest('tr')).toHaveTextContent(/600\.00.*150\.00.*450\.00/);
    expect(within(await screen.findByRole('list', { name: 'Totals in INR' })).getByText(/750\.00/)).toBeInTheDocument();
    // The account's midnights, and the day after the last one, which is not included.
    for (const c of calls.filter((x) => x.url.pathname === '/v1/transfer_totals')) {
      expect(c.url.searchParams.get('from')).toBe('2026-09-30T18:30:00.000Z');
      expect(c.url.searchParams.get('to')).toBe('2026-10-31T18:30:00.000Z');
    }
  });

  it('asks for nothing while the period is wrong, and says why', async () => {
    const { calls } = mockFetch(base);
    renderApp('/transfers/statements?from=2026-10-31&to=2026-10-01');
    expect(await screen.findByText('The last day must not be before the first.')).toBeInTheDocument();
    expect(calls.some((c) => c.url.pathname === '/v1/transfer_totals')).toBe(false);
    await userEvent.setup().selectOptions(screen.getByLabelText('Period'), 'last_month');
    expect(await screen.findByRole('link', { name: 'Seller A' })).toBeInTheDocument();
  });

  it('shows, downloads and prints one recipient’s statement', async () => {
    const user = userEvent.setup();
    mockFetch(base);
    let csv: Blob | undefined;
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: (b: Blob) => ((csv = b), 'blob:x'), revokeObjectURL: () => {} }));
    const print = vi.fn();
    vi.stubGlobal('print', print);
    renderApp('/transfers/recipients/trcp_A?from=2026-11-01&to=2026-11-30');
    const lines = await screen.findByRole('region', { name: 'Statement lines' });
    expect(within(lines).getByRole('link', { name: 'Taken back for a refund' }).closest('tr')).toHaveTextContent(/150\.00/);
    expect(within(lines).getAllByRole('link', { name: 'ORDER-1' })[0]).toHaveAttribute('href', '/payments/pay_1');

    await user.click(screen.getByRole('button', { name: 'Download CSV' }));
    await waitFor(() => expect(csv).toBeDefined());
    const text = await new Promise<string>((done) => {
      const reader = new FileReader();
      reader.onload = () => done(String(reader.result));
      reader.readAsText(csv!);
    });
    const rows = text.trim().split('\r\n');
    expect(rows).toHaveLength(3);
    expect(rows[1]).toContain("transfer,ORDER-1,pay_1,xfr_1,,,'=Lamp,600.00,INR"); // oldest first; text never runs as a formula
    expect(rows[2]).toContain('-150.00,INR');

    await user.click(screen.getByRole('button', { name: 'Print' }));
    const paper = await screen.findByTestId('statement-paper');
    expect(print).toHaveBeenCalledTimes(1);
    expect(paper).toHaveTextContent('From: Acme India');
    expect(paper).toHaveTextContent('Seller A (seller-a)');
    expect(paper).toHaveTextContent('Test mode: no real money moved.');
    expect(paper).toHaveTextContent(/Net .*450\.00/);
    act(() => void window.dispatchEvent(new Event('afterprint')));
    expect(screen.queryByTestId('statement-paper')).not.toBeInTheDocument();
    expect(document.documentElement).not.toHaveClass('print-statement');
  });
});

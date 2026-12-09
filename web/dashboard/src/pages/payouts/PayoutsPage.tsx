import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { settlements } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Settlement, SettlementSummaryRow } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { SelectField } from '../../components/Field';
import { Callout, Money, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatDate } from '../../lib/format';
import { useConnections } from '../../lib/queries';

export const STATE_LABELS: Record<string, string> = { in_transit: 'On the way', paid: 'Paid out', failed: 'Failed', unknown: 'Unknown' };
export const BANK_LABELS: Record<string, string> = { unconfirmed: 'Not checked', received: 'Received', missing: 'Missing' };
const TONES: Record<string, string> = { in_transit: 'processing', paid: 'succeeded', received: 'succeeded', missing: 'failed', unconfirmed: 'neutral' };

export const PayoutState = ({ state }: { state: string }) => <StatusBadge status={TONES[state] ?? state} label={STATE_LABELS[state] ?? state} />;
export const BankStatus = ({ status }: { status: string }) => <StatusBadge status={TONES[status] ?? status} label={BANK_LABELS[status] ?? status} />;

const options = (labels: Record<string, string>) => Object.entries(labels).map(([value, label]) => ({ value, label }));

function Sum({ amount, count, currency, of = 'payout' }: { amount?: number; count?: number; currency: string; of?: string }) {
  if (amount === undefined || count === undefined) return <>—</>;
  return (
    <>
      <Money amount={amount} currency={currency} />
      <br />
      <span className="small muted">{formatCount(count)} {of}{count === 1 ? '' : 's'}</span>
    </>
  );
}

function Summary({ rows }: { rows: SettlementSummaryRow[] }) {
  const conns = useConnections();
  const late = rows.filter((r) => (r.late_count ?? 0) > 0);
  const failed = rows.reduce((n, r) => n + r.failed_count, 0);
  const missing = rows.reduce((n, r) => n + r.missing_count, 0);
  return (
    <Section title="Last 30 days" id="payout-summary">
      {failed > 0 && <Callout tone="danger">{formatCount(failed)} {failed === 1 ? 'payout' : 'payouts'} failed. Check your bank details at the provider.</Callout>}
      {missing > 0 && <Callout tone="danger">You marked {formatCount(missing)} {missing === 1 ? 'payout' : 'payouts'} as missing in your bank account. Ask the provider, and give them the bank reference.</Callout>}
      {late.map((r) => (
        <Callout key={r.connection_id + r.currency} tone="warning">
          {conns.name(r.connection_id)}: <Money amount={r.late} currency={r.currency} /> from {formatCount(r.late_count)} {r.late_count === 1 ? 'payment' : 'payments'} is in no payout after{' '}
          {r.settlement_days} days.
        </Callout>
      ))}
      <Table
        caption="Payouts of the last 30 days by connection"
        captionHidden
        rows={rows}
        rowKey={(r) => r.connection_id + r.currency}
        columns={[
          { header: 'Connection', cell: (r) => <Link to={`/providers/${r.connection_id}`}>{conns.name(r.connection_id)}</Link> },
          { header: 'Waiting for a payout', align: 'right', cell: (r) => <Sum amount={r.waiting} count={r.waiting_count} currency={r.currency} of="payment" /> },
          { header: 'On the way', align: 'right', cell: (r) => <Sum amount={r.in_transit} count={r.in_transit_count} currency={r.currency} /> },
          { header: 'Paid out', align: 'right', cell: (r) => <Sum amount={r.paid} count={r.paid_count} currency={r.currency} /> },
          { header: 'Latest payout', cell: (r) => formatDate(r.latest_settled_at) },
        ]}
      />
      <p className="small muted">
        Waiting is what customers paid, before fees. The other amounts are what reaches your bank.
        {rows.some((r) => r.waiting_partial) && ' There are too many payments to add up: waiting is only a part.'}
      </p>
    </Section>
  );
}

export default function PayoutsPage() {
  const conns = useConnections();
  const [f, setF] = useState({ connection_id: '', state: '', bank_status: '' });
  const filters = { connection_id: f.connection_id || undefined, state: f.state || undefined, bank_status: f.bank_status || undefined };
  const summary = useQuery({ queryKey: ['payouts', 'summary'], queryFn: () => settlements.summary() });
  const list = useCursorList<Settlement>(['payouts', 'list', filters], (c) => settlements.list({ ...filters, ...c }));
  const filtered = Object.values(f).some(Boolean);
  return (
    <>
      <PageHeader title="Payouts" subtitle="What your providers sent to your bank account, and what is still missing." />
      {summary.isError && !summary.data && <ErrorState error={summary.error} onRetry={() => void summary.refetch()} title="Could not load failed, missing and late payouts" />}
      {(summary.data?.rows.length ?? 0) > 0 && <Summary rows={summary.data!.rows} />}
      <div className="filters__form filters__form--inline" role="search" aria-label="Payout filters">
        <SelectField label="Connection" value={f.connection_id} onChange={(e) => setF({ ...f, connection_id: e.target.value })} placeholder="All connections" options={conns.options} />
        <SelectField label="Status" value={f.state} onChange={(e) => setF({ ...f, state: e.target.value })} placeholder="Any status" options={options(STATE_LABELS)} />
        <SelectField label="In your bank" value={f.bank_status} onChange={(e) => setF({ ...f, bank_status: e.target.value })} placeholder="Any" options={options(BANK_LABELS)} />
      </div>
      <QueryState
        query={list}
        isEmpty={list.items.length === 0}
        empty={
          filtered ? (
            <EmptyState title="No payouts found" />
          ) : (
            <EmptyState title="No payouts yet">
              PayMesh reads them every morning from Razorpay, Cashfree, PayU and Stripe. For Adyen and PhonePe, upload their report under{' '}
              <Link to="/reconciliation">Reconciliation</Link>. To see them now, start a run there.
            </EmptyState>
          )
        }
      >
        <Table
          caption="Payouts"
          captionHidden
          rows={list.items}
          rowKey={(s) => s.id}
          columns={[
            { header: 'Payout', cell: (s) => <Link to={`/payouts/${s.id}`} className="mono break">{s.provider_settlement_id}</Link> },
            { header: 'Connection', cell: (s) => conns.name(s.connection_id) },
            { header: 'Date', cell: (s) => formatDate(s.settled_at ?? s.created_at) },
            { header: 'Amount', align: 'right', cell: (s) => <Money amount={s.net} currency={s.currency} /> },
            { header: 'Status', cell: (s) => <PayoutState state={s.state} /> },
            { header: 'In your bank', cell: (s) => <BankStatus status={s.bank_status} /> },
            { header: 'Bank reference', cell: (s) => (s.utr ? <span className="mono break">{s.utr}</span> : '—'), priority: 'low' },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

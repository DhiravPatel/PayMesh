import { useEffect, useState } from 'react';
import { createPortal } from 'react-dom';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { transferStatements } from '../../api/endpoints';
import { describeError } from '../../api/errors';
import { fetchAllPages, useCursorList } from '../../api/pagination';
import type { TransferEntry, TransferRecipient, TransferTotal } from '../../api/types';
import { Button } from '../../components/Button';
import { Money, Section } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { useToast } from '../../components/Toasts';
import { downloadCsv } from '../../lib/csv';
import { formatDateTime, formatPeriod } from '../../lib/format';
import { formatMoney, minorToDecimalString } from '../../lib/money';
import { useTenant } from '../../lib/queries';
import { PeriodPicker, usePeriod } from './PeriodPicker';

/** More lines than this are an export's job. */
const MAX_PAGES = 50;

const typeLabel = (e: TransferEntry) => (e.type === 'transfer' ? 'Transfer' : e.refund_id ? 'Taken back for a refund' : e.type === 'reversal' ? 'Taken back' : e.type);

/** The statement of one recipient for a period: totals and lines, to download or print for them. */
export function RecipientStatement({ recipient: r }: { recipient: TransferRecipient }) {
  const period = usePeriod();
  const toast = useToast();
  const [busy, setBusy] = useState<null | 'csv' | 'print'>(null);
  const [paper, setPaper] = useState<null | { entries: TransferEntry[]; totals: TransferTotal[]; period: string; tz: string }>(null);
  const q = { ...(period.range ?? { from: '', to: '' }), recipient_id: r.id };
  const enabled = period.range !== null;
  const totals = useQuery({ queryKey: ['transfers', 'totals', 'of', q], queryFn: () => transferStatements.totals({ ...q, limit: 100 }), enabled });
  const list = useCursorList<TransferEntry>(['transfers', 'entries', q], (c) => transferStatements.entries({ ...q, ...c }), { enabled });

  /** Every line of the period, oldest first. */
  const all = async () => {
    const entries = await fetchAllPages<TransferEntry>((c) => transferStatements.entries({ ...q, ...c }), MAX_PAGES);
    if (entries.length >= MAX_PAGES * 100) throw new Error('This period has too many lines. Choose a shorter one, or create a data export under Settings.');
    return entries.reverse();
  };
  const run = async (what: 'csv' | 'print') => {
    setBusy(what);
    try {
      const entries = await all();
      if (what === 'csv') {
        downloadCsv(`statement-${r.reference || r.id}-${period.from}-${period.to}.csv`, [
          ['Date', 'Type', 'Order', 'Payment', 'Transfer', 'Reversal', 'Refund', 'Description', 'Amount', 'Currency'],
          ...entries.map((e) => [e.created_at, e.type, e.order_id, e.payment_id, e.transfer_id, e.reversal_id, e.refund_id, e.description, minorToDecimalString(e.amount, e.currency), e.currency]),
        ]);
      } else {
        const t = await transferStatements.totals({ ...q, limit: 100 });
        setPaper({ entries, totals: t.data, period: formatPeriod(q.from, q.to, period.tz), tz: period.tz });
      }
    } catch (e) {
      toast.error(describeError(e));
    } finally {
      setBusy(null);
    }
  };
  const empty = list.items.length === 0;

  return (
    <Section
      title="Statement"
      id="rcp-statement"
      actions={
        <>
          <Button size="sm" onClick={() => void run('csv')} loading={busy === 'csv'} disabled={!enabled || empty || busy !== null}>
            Download CSV
          </Button>
          <Button size="sm" onClick={() => void run('print')} loading={busy === 'print'} disabled={!enabled || empty || busy !== null}>
            Print
          </Button>
        </>
      }
    >
      <PeriodPicker period={period} />
      {enabled && (
        <QueryState
          query={list}
          isEmpty={empty}
          empty={<EmptyState title="Nothing moved in this period">Transfers appear here once the provider has processed them.</EmptyState>}
        >
          {totals.data?.data.map((t) => (
            <p key={t.currency}>
              <strong>
                Net <Money amount={t.net} currency={t.currency} />
              </strong>{' '}
              <span className="muted">
                (<Money amount={t.transferred} currency={t.currency} /> transferred, <Money amount={t.reversed} currency={t.currency} /> taken back)
              </span>
            </p>
          ))}
          <Table
            caption="Statement lines"
            captionHidden
            rows={list.items}
            rowKey={(e) => e.id}
            columns={[
              { header: 'Date', cell: (e) => formatDateTime(e.created_at) },
              { header: 'Type', cell: (e) => <Link to={`/transfers/${e.transfer_id}`}>{typeLabel(e)}</Link> },
              { header: 'Order', cell: (e) => <Link to={`/payments/${e.payment_id}`}>{e.order_id || e.payment_id}</Link> },
              { header: 'Description', cell: (e) => e.description || '—', priority: 'low' },
              { header: 'Amount', align: 'right', cell: (e) => <Money amount={e.amount} currency={e.currency} /> },
            ]}
          />
          <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
        </QueryState>
      )}
      {paper && <StatementPaper recipient={r} {...paper} onDone={() => setPaper(null)} />}
    </Section>
  );
}

/** The statement as printed (or saved as PDF): everything else on the page is left out. */
function StatementPaper({
  recipient: r,
  entries,
  totals,
  period,
  tz,
  onDone,
}: {
  recipient: TransferRecipient;
  entries: TransferEntry[];
  totals: TransferTotal[];
  period: string;
  tz: string;
  onDone: () => void;
}) {
  const tenant = useTenant();
  useEffect(() => {
    const root = document.documentElement;
    root.classList.add('print-statement');
    window.addEventListener('afterprint', onDone);
    window.print();
    return () => {
      root.classList.remove('print-statement');
      window.removeEventListener('afterprint', onDone);
    };
    // Printed once, when it appears.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  return createPortal(
    <div className="statement-print" data-testid="statement-paper">
      <h1>Statement</h1>
      <p>
        From: {tenant.data?.name}
        <br />
        To: {r.name}
        {r.reference && ` (${r.reference})`}, account {r.provider_account_id}
        <br />
        Period: {period} ({tz} time)
        {!r.livemode && (
          <>
            <br />
            Test mode: no real money moved.
          </>
        )}
      </p>
      <table>
        <thead>
          <tr>
            <th>Date</th>
            <th>Type</th>
            <th>Order</th>
            <th>Description</th>
            <th className="num">Amount</th>
          </tr>
        </thead>
        <tbody>
          {entries.map((e) => (
            <tr key={e.id}>
              <td>{new Date(e.created_at).toLocaleString(undefined, { timeZone: tz, dateStyle: 'medium', timeStyle: 'short' })}</td>
              <td>{typeLabel(e)}</td>
              <td>{e.order_id || e.payment_id}</td>
              <td>{e.description}</td>
              <td className="num">{formatMoney(e.amount, e.currency)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {totals.map((t) => (
        <p key={t.currency}>
          Transferred {formatMoney(t.transferred, t.currency)}, taken back {formatMoney(t.reversed, t.currency)}. <strong>Net {formatMoney(t.net, t.currency)}</strong>
        </p>
      ))}
    </div>,
    document.body,
  );
}

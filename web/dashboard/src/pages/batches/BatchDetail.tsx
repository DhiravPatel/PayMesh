import { useEffect, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { batches } from '../../api/endpoints';
import { describeError } from '../../api/errors';
import { fetchAllPages, useCursorList } from '../../api/pagination';
import type { Batch, BatchRow } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { SelectField } from '../../components/Field';
import { Callout, DescriptionList, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { useToast } from '../../components/Toasts';
import { downloadCsv } from '../../lib/csv';
import type { Cell } from '../../lib/csv';
import { formatCount, formatDateTime, humanize, sentence } from '../../lib/format';
import { minorToDecimalString } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useTenant } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';
import { isRunning, typeLabel } from './BatchesList';
import { countOf, lookupKey } from './rows';
import type { PaymentLookup } from './rows';
import { usePaymentLookups } from './usePaymentLookups';

export const ROW_STATUSES = ['pending', 'created', 'failed', 'skipped'];
const POLL = 2000;

/**
 * The currency of a row's amount. A payment link's row always says it; a refund's row says it only
 * when the request did (the dashboard always sends it, the API does not need it), and its amount is
 * in the currency of the payment, which need not be the account's.
 */
export function rowCurrency(r: BatchRow, type: string, accountCurrency: string, payment?: PaymentLookup): string | undefined {
  if (r.currency) return r.currency;
  if (type !== 'refunds') return accountCurrency;
  return payment && 'currency' in payment ? payment.currency : undefined;
}

/**
 * The rows as a file. `currencyOf` says the currency of a row's amount, or undefined when it is not
 * known: then the amount is only in `amount_minor`, in the smallest unit of that currency.
 */
export function resultsTable(rows: BatchRow[], currencyOf: (r: BatchRow) => string | undefined): Cell[][] {
  return [
    ['row', 'status', 'id', 'url', 'reference', 'payment_id', 'order_id', 'amount', 'currency', 'error', 'amount_minor'],
    ...rows.map((r) => {
      const currency = r.amount === undefined ? undefined : currencyOf(r);
      return [
        r.row_number,
        r.status,
        r.object_id,
        r.url,
        r.reference,
        r.payment_id,
        r.order_id,
        r.amount === undefined || !currency ? '' : minorToDecimalString(r.amount, currency),
        currency ?? '',
        r.error?.message,
        r.amount,
      ];
    }),
  ];
}

/** A refund's amount whose currency is not known yet (or cannot be): in minor units, said so. */
function AmountOf({ amount, currency }: { amount: number; currency?: string }) {
  if (currency) return <Money amount={amount} currency={currency} />;
  return (
    <>
      {formatCount(amount)} <span className="muted small">in minor units</span>
    </>
  );
}

export default function BatchDetail() {
  const { id = '' } = useParams();
  const qc = useQueryClient();
  const toast = useToast();
  const canLinks = useCan('payment_links:manage');
  const canRefund = useCan('refunds:create');
  const base = useTenant().data?.default_currency ?? 'INR';
  const [status, setStatus] = useState('');
  const [cancelling, setCancelling] = useState(false);
  const [downloading, setDownloading] = useState(false);

  // Neither query polls while the tab is hidden.
  const q = useQuery({
    queryKey: ['batches', 'detail', id],
    queryFn: () => batches.get(id),
    refetchInterval: (s) => (s.state.data && isRunning(s.state.data) ? POLL : false),
  });
  const running = q.data ? isRunning(q.data) : false;
  const rows = useCursorList<BatchRow>(['batches', 'rows', id, status], (c) => batches.rows(id, { ...c, status: status || undefined }), {
    limit: 50,
    enabled: q.isSuccess,
    refetchInterval: running ? POLL : false,
  });

  // The payments of refund rows that do not say the currency of their amount (the rows on this page).
  const type = q.data?.type ?? '';
  const lookups = usePaymentLookups(type === 'refunds' ? rows.items.filter((r) => r.amount !== undefined && !r.currency && (r.payment_id || r.order_id)).map(lookupKey) : []);
  const currencyOf = (r: BatchRow) => rowCurrency(r, type, base, r.payment_id || r.order_id ? lookups.get(lookupKey(r)) : undefined);

  // Once it has ended: the last rows, and the lists of what it made.
  const wasRunning = useRef(false);
  useEffect(() => {
    if (wasRunning.current && !running) {
      for (const queryKey of [['batches', 'rows', id], ['batches', 'list'], ['payment_links'], ['refunds'], ['payments']]) void qc.invalidateQueries({ queryKey });
    }
    wasRunning.current = running;
  }, [running, qc, id]);

  const cancel = useApiMutation({
    fn: (_: void, key) => batches.cancel(id, key),
    invalidate: [['batches']],
    silentError: true,
    successMessage: 'Batch cancelled.',
  });

  if (q.isPending) return <Loading label="Loading batch…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const b: Batch = q.data;
  const refunds = b.type === 'refunds';
  const done = b.total - b.pending;

  const download = async () => {
    setDownloading(true);
    try {
      const all = await fetchAllPages<BatchRow>((c) => batches.rows(id, c));
      downloadCsv(`${b.id}-results.csv`, resultsTable(all, currencyOf));
    } catch (e) {
      toast.error(describeError(e));
    } finally {
      setDownloading(false);
    }
  };

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/batches', label: 'Batches' }}
        title={
          <>
            {b.name || (refunds ? 'Bulk refund' : 'Bulk payment links')} <StatusBadge status={b.status} />
          </>
        }
        subtitle={<Mono>{b.id}</Mono>}
        actions={
          running &&
          (refunds ? canRefund : canLinks) && (
            <Button variant="danger" onClick={() => setCancelling(true)}>
              Cancel batch
            </Button>
          )
        }
      />
      {b.error && (
        <Callout tone="danger">
          <p>
            <strong>PayMesh stopped this batch.</strong> {sentence(b.error)}
          </p>
        </Callout>
      )}
      {running && b.wait_until && (
        <Callout tone="warning">
          <p>
            <strong>Waiting until {formatDateTime(b.wait_until)}.</strong> It goes on by itself. {sentence(b.wait_reason ?? '')}
          </p>
        </Callout>
      )}
      <Section title="Progress" id="batch-progress">
        <p id="batch-progress-text">
          {formatCount(done)} of {countOf(b.total, 'row')} done
        </p>
        <div className="progress" role="progressbar" aria-labelledby="batch-progress-text" aria-valuemin={0} aria-valuemax={b.total} aria-valuenow={done}>
          <span className="progress__fill" style={{ width: `${b.total ? (done / b.total) * 100 : 0}%` }} />
        </div>
        <DescriptionList
          items={[
            ['Type', typeLabel(b.type)],
            ['Created', formatCount(b.created)],
            ['Failed', formatCount(b.failed)],
            ['Skipped', formatCount(b.skipped)],
            ['Waiting', formatCount(b.pending)],
            ['Started', formatDateTime(b.created_at)],
            ['Ended', formatDateTime(b.completed_at)],
          ]}
        />
        {refunds && <p className="muted small">A created refund may still fail at the provider. Open it to see its status.</p>}
      </Section>
      <Section
        title="Rows"
        id="batch-rows"
        actions={
          <Button size="sm" onClick={() => void download()} loading={downloading}>
            Download results CSV
          </Button>
        }
      >
        <div className="filters__form filters__form--inline" role="search" aria-label="Row filters">
          <SelectField
            label="Status"
            value={status}
            onChange={(e) => setStatus(e.target.value)}
            placeholder="Any status"
            options={ROW_STATUSES.map((s) => ({ value: s, label: humanize(s) }))}
          />
        </div>
        <QueryState query={rows} isEmpty={rows.items.length === 0} empty={<EmptyState title="No rows with this status" />}>
          <Table
            caption="Rows of the batch"
            captionHidden
            rows={rows.items}
            rowKey={(r) => r.id}
            columns={[
              { header: 'Row', align: 'right', cell: (r) => r.row_number },
              refunds
                ? {
                    header: 'Payment',
                    cell: (r) =>
                      r.payment_id ? (
                        <Link to={`/payments/${r.payment_id}`} className="mono">
                          {r.payment_id}
                        </Link>
                      ) : (
                        <>Order {r.order_id}</>
                      ),
                  }
                : { header: 'Reference', cell: (r) => r.reference || '—' },
              {
                header: 'Amount',
                align: 'right',
                cell: (r) => (r.amount === undefined ? (refunds ? 'Everything left' : '—') : <AmountOf amount={r.amount} currency={currencyOf(r)} />),
              },
              ...(refunds ? [{ header: 'Refund reference', cell: (r: BatchRow) => r.reference || '—', priority: 'low' as const }] : []),
              { header: 'Status', cell: (r) => <StatusBadge status={r.status} /> },
              {
                header: refunds ? 'Refund' : 'Payment link',
                cell: (r) =>
                  r.object_id ? (
                    <Link to={`/${refunds ? 'refunds' : 'payment-links'}/${r.object_id}`} className="mono">
                      {r.object_id}
                    </Link>
                  ) : (
                    '—'
                  ),
              },
              { header: 'Problem', cell: (r) => (r.error ? sentence(r.error.message) : '—') },
            ]}
          />
          <Pagination page={rows.page} hasPrev={rows.hasPrev} hasNext={rows.hasNext} onPrev={rows.prev} onNext={rows.next} isFetching={rows.isFetching} />
        </QueryState>
      </Section>
      <ConfirmDialog
        open={cancelling}
        onClose={() => setCancelling(false)}
        title="Cancel batch"
        confirmLabel="Stop the batch"
        onConfirm={() => cancel.mutateAsync()}
        effect={<p>The rows that are still waiting are skipped. {refunds ? 'Refunds that were made stay.' : 'Payment links that were made stay.'}</p>}
      />
    </>
  );
}

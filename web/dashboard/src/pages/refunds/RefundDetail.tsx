import { useState } from 'react';
import { useQueries, useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { refunds, transfers } from '../../api/endpoints';
import { describeError, isApiError } from '../../api/errors';
import type { Refund, RefundTransferReversal } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { Callout, DescriptionList, JsonViewer, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { ErrorState, Loading } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';
import { RefundReversalStatusBadge, ReversalStatusBadge, transfersOfPayment } from '../transfers/transfer';

export default function RefundDetail() {
  const { id = '' } = useParams();
  const [confirmCancel, setConfirmCancel] = useState(false);
  const canCancel = useCan('refunds:create');
  const q = useQuery({ queryKey: ['refunds', 'detail', id], queryFn: () => refunds.get(id) });
  const sync = useApiMutation({
    fn: (_: void, key) => refunds.sync(id, key),
    invalidate: [['refunds'], ['payments']],
    successMessage: 'Refund status refreshed from the provider.',
  });
  const cancel = useApiMutation({
    fn: (_: void, key) => refunds.cancel(id, key),
    invalidate: [['refunds'], ['payments']],
    silentError: true,
    successMessage: 'Refund cancelled.',
  });

  if (q.isPending) return <Loading label="Loading refund…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const r = q.data;
  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/refunds', label: 'Refunds' }}
        title={
          <>
            <Money amount={r.amount} currency={r.currency} /> <StatusBadge status={r.status} />
          </>
        }
        subtitle={<Mono>{r.id}</Mono>}
        actions={
          <>
            {(r.status === 'processing' || r.status === 'unknown' || r.status === 'pending') && (
              <Button onClick={() => sync.mutate()} loading={sync.isPending}>
                Sync with provider
              </Button>
            )}
            {r.status === 'pending' && canCancel && (
              <Button variant="danger" onClick={() => setConfirmCancel(true)}>
                Cancel refund
              </Button>
            )}
          </>
        }
      />
      <Section title="Refund" id="refund-summary">
        <DescriptionList
          items={[
            ['Payment', <Link key="p" to={`/payments/${r.payment_id}`} className="mono">{r.payment_id}</Link>],
            ['Amount', <Money key="a" amount={r.amount} currency={r.currency} />],
            ['Status', <StatusBadge key="s" status={r.status} />],
            ['Reason', humanize(r.reason)],
            ['Origin', humanize(r.origin)],
            ['Provider', r.provider],
            ['Provider refund ID', r.provider_refund_id ?? '—'],
            ['Speed requested / processed', `${humanize(r.speed_requested)} / ${humanize(r.speed_processed)}`],
            ['ARN', r.arn ?? '—'],
            ['UTR / RRN', r.utr ?? r.rrn ?? '—'],
            r.refund_reference ? ['Merchant reference', r.refund_reference] : null,
            r.failure_code ? ['Failure code', r.failure_code] : null,
            ['Created', formatDateTime(r.created_at)],
            ['Updated', formatDateTime(r.updated_at)],
          ]}
        />
        {Object.keys(r.metadata ?? {}).length > 0 && <JsonViewer value={r.metadata} label="Metadata" collapsed />}
      </Section>
      <RefundTransfers refund={r} />
      <ConfirmDialog
        open={confirmCancel}
        onClose={() => setConfirmCancel(false)}
        title="Cancel refund"
        confirmLabel="Cancel refund"
        onConfirm={() => cancel.mutateAsync()}
        effect={
          <p>
            The scheduled refund of <strong>{formatMoney(r.amount, r.currency)}</strong> will not be sent to the provider and the
            reserved amount is released back to the payment’s refundable balance.
          </p>
        }
      />
    </>
  );
}

/** How a refund made with reverse_transfers takes the payment's transfers back; nothing for any other refund (404). */
function RefundTransfers({ refund: r }: { refund: Refund }) {
  const q = useQuery({
    queryKey: ['refunds', 'transfer_reversal', r.id],
    queryFn: async (): Promise<RefundTransferReversal | null> => {
      try {
        return await refunds.transferReversal(r.id);
      } catch (e) {
        if (isApiError(e) && e.status === 404) return null;
        throw e;
      }
    },
    // The reversals are made within about a minute of the refund's success.
    refetchInterval: (query) => {
      const s = query.state.data?.status;
      return s === 'reversing' || (s === 'pending' && r.status === 'succeeded') ? 10_000 : false;
    },
  });
  const tr = q.data;
  const ids = tr?.reversal_ids ?? [];
  // A reversal is read through its transfer: the payment's transfers, then their reversals.
  const xfrs = useQuery({ ...transfersOfPayment(r.payment_id), enabled: ids.length > 0 });
  const lists = useQueries({
    queries: (ids.length > 0 ? (xfrs.data ?? []) : []).map((t) => ({
      queryKey: ['transfers', 'reversals', t.id],
      queryFn: () => transfers.reversals(t.id),
    })),
  });
  const found = new Map(lists.flatMap((l) => l.data?.data ?? []).map((v) => [v.id, v]));

  if (q.isError) {
    return (
      <p className="form-error" role="alert">
        Could not load the transfers this refund takes back: {describeError(q.error)}{' '}
        <Button variant="ghost" size="sm" onClick={() => void q.refetch()}>
          Retry
        </Button>
      </p>
    );
  }
  if (!tr) return null;
  return (
    <Section title="Transfers taken back" id="refund-transfers">
      <p className="small">
        <RefundReversalStatusBadge status={tr.status} />{' '}
        {tr.status === 'pending' && 'Waits for the refund to succeed. Nothing is taken back before.'}
        {tr.status === 'reversing' && 'The recipients are giving back their shares.'}
        {tr.status === 'done' && (ids.length > 0 ? 'Every recipient gave back their share.' : 'Nothing was left to take back.')}
        {tr.status === 'skipped' && `The refund did not succeed, so nothing was taken back${tr.failure_message ? `: ${tr.failure_message}` : ''}.`}
      </p>
      {tr.status === 'failed' && (
        <Callout tone="danger">
          <strong>A share could not be taken back: {tr.failure_message || 'no reason was given'}.</strong> Reverse the rest from each transfer.
        </Callout>
      )}
      {ids.length > 0 && (
        <Table
          caption="Reversals made by this refund"
          captionHidden
          rows={ids.map((id) => found.get(id) ?? { id })}
          rowKey={(v) => v.id}
          columns={[
            { header: 'Reversal', cell: (v) => <Mono>{v.id}</Mono> },
            {
              header: 'Transfer',
              cell: (v) =>
                'transfer_id' in v ? (
                  <Link to={`/transfers/${v.transfer_id}`} className="mono">
                    {v.transfer_id}
                  </Link>
                ) : (
                  '—'
                ),
            },
            { header: 'Amount', align: 'right', cell: (v) => ('amount' in v ? <Money amount={v.amount} currency={r.currency} /> : '—') },
            { header: 'Status', cell: (v) => ('status' in v ? <ReversalStatusBadge status={v.status} /> : '—') },
            { header: 'Provider’s answer', cell: (v) => ('failure_message' in v && v.failure_message) || '—' },
          ]}
        />
      )}
    </Section>
  );
}

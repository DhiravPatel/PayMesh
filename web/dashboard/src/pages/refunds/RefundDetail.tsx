import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { refunds } from '../../api/endpoints';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { DescriptionList, JsonViewer, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { ErrorState, Loading } from '../../components/States';
import { formatDateTime, humanize } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';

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

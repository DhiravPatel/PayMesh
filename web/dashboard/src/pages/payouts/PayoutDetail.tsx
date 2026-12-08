import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { settlements } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { SettlementTransaction } from '../../api/types';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { TextAreaField } from '../../components/Field';
import { CopyButton, DescriptionList, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatDate, formatDateTime, humanize } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useConnections } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';
import { BankStatus, PayoutState } from './PayoutsPage';

type Check = 'received' | 'missing' | 'unconfirmed';

export default function PayoutDetail() {
  const { id = '' } = useParams();
  const conns = useConnections();
  const canCheck = useCan('reconciliation:resolve');
  const q = useQuery({ queryKey: ['payouts', 'detail', id], queryFn: () => settlements.get(id) });
  const items = useCursorList<SettlementTransaction>(['payouts', 'transactions', id], (c) => settlements.transactions(id, c));
  const [check, setCheck] = useState<Check | null>(null);
  const [note, setNote] = useState('');
  const save = useApiMutation({
    fn: (body: { status: Check; note?: string }, key) => settlements.bankCheck(id, body, key),
    invalidate: [['payouts']],
    silentError: true,
    successMessage: 'Saved.',
  });
  if (q.isPending) return <Loading label="Loading payout…" />;
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const s = q.data;
  const money = (amount?: number) => <Money amount={amount} currency={s.currency} />;
  const open = (c: Check) => {
    setNote('');
    setCheck(c);
  };
  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/payouts', label: 'Payouts' }}
        title={<>{money(s.net)} <PayoutState state={s.state} /></>}
        subtitle={<><Mono>{s.provider_settlement_id}</Mono> · {conns.name(s.connection_id)} · {formatDate(s.settled_at ?? s.created_at)}</>}
      />
      <Section
        title="In your bank account"
        id="payout-bank"
        actions={
          canCheck && (
            <>
              {s.bank_status !== 'received' && <Button size="sm" onClick={() => open('received')}>Mark as received</Button>}
              {s.bank_status !== 'missing' && <Button size="sm" onClick={() => open('missing')}>Mark as missing</Button>}
              {s.bank_status !== 'unconfirmed' && <Button size="sm" onClick={() => open('unconfirmed')}>Undo</Button>}
            </>
          )
        }
      >
        <DescriptionList
          items={[
            ['Status', <BankStatus key="b" status={s.bank_status} />],
            ['Look for', money(s.net)],
            ['Bank reference', s.utr ? <span key="u"><Mono>{s.utr}</Mono> <CopyButton value={s.utr} label="Copy" /></span> : 'The provider has not sent one'],
            s.bank_checked_at ? ['Checked', `${formatDateTime(s.bank_checked_at)} by ${s.bank_checked_by ?? 'an API key'}`] : null,
            s.bank_note ? ['Note', s.bank_note] : null,
          ]}
        />
      </Section>
      <Section title="How the amount adds up" id="payout-parts">
        {s.gross === undefined ? (
          <p>The provider did not say which payments this payout contains.</p>
        ) : (
          <DescriptionList
            items={[
              ['Payments', money(s.gross)],
              s.refunds ? ['Refunds', money(-s.refunds)] : null,
              s.chargebacks ? ['Chargebacks', money(-s.chargebacks)] : null,
              ['Fees', money(-(s.fees ?? 0))],
              s.tax ? ['Tax on fees', money(-s.tax)] : null,
              s.adjustments ? ['Adjustments', money(s.adjustments)] : null,
              [<strong key="k">Payout</strong>, <strong key="v">{money(s.net)}</strong>],
            ]}
          />
        )}
      </Section>
      <Section title={`Transactions (${formatCount(s.item_count)})`} id="payout-transactions">
        <QueryState query={items} isEmpty={items.items.length === 0} empty={<EmptyState title="No transactions reported" />}>
          <Table
            caption="Transactions of this payout"
            captionHidden
            rows={items.items}
            rowKey={(t) => t.id}
            columns={[
              { header: 'Type', cell: (t) => humanize(t.kind) },
              {
                header: 'PayMesh object',
                cell: (t) =>
                  t.refund_id ? (
                    <Link to={`/refunds/${t.refund_id}`} className="mono break">{t.refund_id}</Link>
                  ) : t.payment_id ? (
                    <Link to={`/payments/${t.payment_id}`} className="mono break">{t.payment_id}</Link>
                  ) : (
                    '—'
                  ),
              },
              { header: 'Provider ID', cell: (t) => <span className="mono break">{t.provider_refund_id || t.provider_payment_id || '—'}</span>, priority: 'low' },
              { header: 'Amount', align: 'right', cell: (t) => <Money amount={t.amount} currency={t.currency} /> },
              { header: 'Fee and tax', align: 'right', cell: (t) => (t.fee === undefined ? '—' : <Money amount={t.fee + (t.tax ?? 0)} currency={s.currency} />) },
              { header: 'Net', align: 'right', cell: (t) => (t.net === undefined ? '—' : money(t.net)) },
              { header: 'Date', cell: (t) => formatDate(t.occurred_at), priority: 'low' },
            ]}
          />
          <Pagination page={items.page} hasPrev={items.hasPrev} hasNext={items.hasNext} onPrev={items.prev} onNext={items.next} isFetching={items.isFetching} />
        </QueryState>
      </Section>
      <ConfirmDialog
        open={check !== null}
        onClose={() => setCheck(null)}
        title={check === 'received' ? 'The payout is in your bank account' : check === 'missing' ? 'The payout is missing' : 'Undo the bank check'}
        tone="primary"
        confirmLabel="Save"
        onConfirm={() => save.mutateAsync({ status: check!, ...(note.trim() ? { note: note.trim() } : {}) })}
        effect={
          <p>
            {check === 'missing'
              ? 'PayMesh keeps showing it on the Payouts page. Ask the provider, and give them the bank reference.'
              : 'This is only a note for your team. Nothing changes at the provider.'}
          </p>
        }
      >
        <TextAreaField label="Note (optional)" rows={2} maxLength={500} value={note} onChange={(e) => setNote(e.target.value)} />
      </ConfirmDialog>
    </>
  );
}

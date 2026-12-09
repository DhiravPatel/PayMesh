import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { mandates, payments } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Payment } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { Callout, CopyButton, DescriptionList, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';
import { useConnections } from '../../lib/queries';
import { DebitMandate } from './DebitMandate';

type Action = 'pause' | 'resume' | 'revoke';

export default function MandateDetail() {
  const { id = '' } = useParams();
  const conns = useConnections();
  const [pending, setPending] = useState<Action | null>(null);
  const [debiting, setDebiting] = useState(false);
  const canManage = useCan('mandates:manage');
  const q = useQuery({
    queryKey: ['mandates', 'detail', id],
    queryFn: () => mandates.get(id),
    // Shows the customer's approval without a reload.
    refetchInterval: (s) => (['requires_customer_action', 'pending_confirmation'].includes(s.state.data?.status ?? '') ? 5000 : false),
  });
  const execs = useCursorList<Payment>(['payments', 'by-mandate', id], (c) => payments.list({ ...c, mandate_id: id }), { enabled: q.isSuccess });
  const act = useApiMutation({
    fn: (a: Action, key) => mandates.action(id, a, key),
    invalidate: [['mandates']],
    silentError: true,
    successMessage: (r, a) =>
      a === 'revoke' && !['active', 'paused', 'revoked'].includes(r.status) ? 'Approval withdrawn.' : a === 'revoke' && r.status !== 'revoked' ? 'Revocation sent. The provider confirms it soon.' : `Mandate ${a === 'pause' ? 'paused' : a === 'resume' ? 'resumed' : 'revoked'}.`,
  });

  if (q.isPending) return <Loading label="Loading mandate…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const m = q.data;
  const limit = formatMoney(m.max_amount, m.currency);
  const usable = ['active', 'paused'].includes(m.status) && !m.revoke_requested_at;
  const open = ['created', 'requires_customer_action', 'pending_confirmation'].includes(m.status);
  const withdrawable = open && !m.revoke_requested_at && !m.setup_payment_id;
  const effects: Record<Action, string> = {
    pause: `No new debits (up to ${limit} ${m.frequency}) can be made until you resume. The customer's approval stays in place at the provider.`,
    resume: `Debits of up to ${limit} (${m.frequency}) may be executed again on this mandate.`,
    revoke: open
      ? 'The approval link stops working. If the customer still approves on a provider page they have open, the mandate is cancelled at once.'
      : `The mandate is cancelled at the provider. No further debits are possible; the customer must set up a new mandate to pay recurringly again. This cannot be undone.`,
  };

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/mandates', label: 'Mandates' }}
        title={<>Mandate <StatusBadge status={m.status} /></>}
        subtitle={<Mono>{m.id}</Mono>}
        actions={
          canManage &&
          (usable || withdrawable) && (
            <>
              {m.status === 'active' && (
                <Button variant="primary" onClick={() => setDebiting(true)}>
                  Debit customer
                </Button>
              )}
              {m.status === 'active' && <Button onClick={() => setPending('pause')}>Pause</Button>}
              {m.status === 'paused' && <Button onClick={() => setPending('resume')}>Resume</Button>}
              <Button variant="danger" onClick={() => setPending('revoke')}>
                {open ? 'Withdraw' : 'Revoke'}
              </Button>
            </>
          )
        }
      />
      {m.revoke_requested_at && (open || ['active', 'paused'].includes(m.status)) && (
        <Callout tone="warning">{open ? 'The approval was withdrawn.' : 'The provider is cancelling this mandate. It takes no more debits.'}</Callout>
      )}
      {m.checkout_url && (
        <Section title="Approval link" id="mandate-approval">
          <p>Send this link to the customer. They can be debited after they approve.{m.approve_by && ` It works until ${formatDateTime(m.approve_by)}.`}</p>
          {m.failure_code && <p>The last try did not work: {m.failure_message || humanize(m.failure_code)}. The customer can use the same link again.</p>}
          <div className="secret-box">
            <span className="mono break">{m.checkout_url}</span>
            <CopyButton value={m.checkout_url} label="Copy link" />
          </div>
        </Section>
      )}
      <Section title="Mandate" id="mandate-summary">
        <DescriptionList
          items={[
            ['Customer', <Link key="c" to={`/customers/${m.customer_id}`} className="mono">{m.customer_id}</Link>],
            ['Connection', <Link key="cn" to={`/providers/${m.connection_id}`}>{conns.name(m.connection_id)}</Link>],
            ['Provider', m.provider],
            ['Method', humanize(m.method?.type)],
            ['Amount rule', humanize(m.amount_rule)],
            ['Maximum amount', <Money key="m" amount={m.max_amount} currency={m.currency} />],
            ['Frequency', humanize(m.frequency)],
            ['Start', formatDateTime(m.start_at)],
            ['End', formatDateTime(m.end_at)],
            ['Provider mandate ID', m.provider_mandate_id ?? '—'],
            (m.failure_message || m.failure_code) && !m.checkout_url ? ['Failure', m.failure_message || humanize(m.failure_code)] : null,
            ['Created', formatDateTime(m.created_at)],
          ]}
        />
      </Section>
      <Section title="Debits" id="mandate-executions">
        <QueryState query={execs} isEmpty={execs.items.length === 0} empty={<EmptyState title="No debits yet" />}>
          <Table
            caption="Debits of this mandate"
            captionHidden
            rows={execs.items}
            rowKey={(p) => p.id}
            columns={[
              { header: 'Payment', cell: (p) => <Link to={`/payments/${p.id}`} className="mono">{p.id}</Link> },
              { header: 'Amount', align: 'right', cell: (p) => <Money amount={p.amount} currency={p.currency} /> },
              { header: 'Status', cell: (p) => <StatusBadge status={p.status} /> },
              { header: 'Created', cell: (p) => formatDateTime(p.created_at) },
            ]}
          />
          <Pagination page={execs.page} hasPrev={execs.hasPrev} hasNext={execs.hasNext} onPrev={execs.prev} onNext={execs.next} isFetching={execs.isFetching} />
        </QueryState>
      </Section>
      <DebitMandate mandate={m} open={debiting} onClose={() => setDebiting(false)} />
      <ConfirmDialog
        open={pending !== null}
        onClose={() => setPending(null)}
        title={pending ? (pending === 'revoke' && open ? 'Withdraw approval' : `${humanize(pending)} mandate`) : ''}
        tone={pending === 'resume' ? 'primary' : 'danger'}
        confirmLabel={pending ? (pending === 'revoke' && open ? 'Withdraw approval' : `${humanize(pending)} mandate`) : 'Confirm'}
        onConfirm={() => act.mutateAsync(pending!)}
        effect={<p>{pending ? effects[pending] : ''}</p>}
      />
    </>
  );
}

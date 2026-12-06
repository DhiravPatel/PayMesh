import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { mandates, payments } from '../../api/endpoints';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { DescriptionList, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useApiMutation } from '../../lib/useApiMutation';
import { useConnections } from '../../lib/queries';

type Action = 'pause' | 'resume' | 'revoke';

export default function MandateDetail() {
  const { id = '' } = useParams();
  const conns = useConnections();
  const [pending, setPending] = useState<Action | null>(null);
  const q = useQuery({ queryKey: ['mandates', 'detail', id], queryFn: () => mandates.get(id) });
  const execs = useQuery({
    queryKey: ['payments', 'by-mandate', id],
    queryFn: () => payments.list({ limit: 20, mandate_id: id }),
    enabled: q.isSuccess,
  });
  const act = useApiMutation({
    fn: (a: Action, key) => mandates.action(id, a, key),
    invalidate: [['mandates']],
    silentError: true,
    successMessage: (_r, a) => `Mandate ${a === 'pause' ? 'paused' : a === 'resume' ? 'resumed' : 'revoked'}.`,
  });

  if (q.isPending) return <Loading label="Loading mandate…" />;
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const m = q.data;
  const limit = formatMoney(m.max_amount, m.currency);
  const effects: Record<Action, string> = {
    pause: `No new debits (up to ${limit} ${m.frequency}) will be executed until you resume. The customer's mandate stays registered with the provider where pausing is supported.`,
    resume: `Debits of up to ${limit} (${m.frequency}) may be executed again on this mandate.`,
    revoke: `The mandate is cancelled at the provider. No further debits are possible; the customer must set up a new mandate to pay recurringly again. This cannot be undone.`,
  };

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/mandates', label: 'Mandates' }}
        title={<>Mandate <StatusBadge status={m.status} /></>}
        subtitle={<Mono>{m.id}</Mono>}
        actions={
          <>
            {m.status === 'active' && <Button onClick={() => setPending('pause')}>Pause</Button>}
            {m.status === 'paused' && <Button onClick={() => setPending('resume')}>Resume</Button>}
            {['active', 'paused', 'pending_confirmation', 'requires_customer_action', 'created'].includes(m.status) && (
              <Button variant="danger" onClick={() => setPending('revoke')}>
                Revoke
              </Button>
            )}
          </>
        }
      />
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
            ['Created', formatDateTime(m.created_at)],
          ]}
        />
      </Section>
      <Section title="Executions" id="mandate-executions">
        <QueryState query={execs} isEmpty={(execs.data?.data.length ?? 0) === 0} empty={<EmptyState title="No executions yet" />}>
          <Table
            caption="Mandate executions"
            captionHidden
            rows={execs.data?.data ?? []}
            rowKey={(p) => p.id}
            columns={[
              { header: 'Payment', cell: (p) => <Link to={`/payments/${p.id}`} className="mono">{p.id}</Link> },
              { header: 'Amount', align: 'right', cell: (p) => <Money amount={p.amount} currency={p.currency} /> },
              { header: 'Status', cell: (p) => <StatusBadge status={p.status} /> },
              { header: 'Created', cell: (p) => formatDateTime(p.created_at) },
            ]}
          />
        </QueryState>
      </Section>
      <ConfirmDialog
        open={pending !== null}
        onClose={() => setPending(null)}
        title={pending ? `${humanize(pending)} mandate` : ''}
        tone={pending === 'resume' ? 'primary' : 'danger'}
        confirmLabel={pending ? `${humanize(pending)} mandate` : 'Confirm'}
        onConfirm={() => act.mutateAsync(pending!)}
        effect={<p>{pending ? effects[pending] : ''}</p>}
      />
    </>
  );
}

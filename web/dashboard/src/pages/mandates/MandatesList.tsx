import { useState } from 'react';
import { Link } from 'react-router-dom';
import { mandates } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Mandate } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { SelectField } from '../../components/Field';
import { Money, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useConnections } from '../../lib/queries';
import { CreateMandate } from './CreateMandate';

const STATUSES = ['created', 'requires_customer_action', 'pending_confirmation', 'active', 'paused', 'revoked', 'expired', 'failed'];

export default function MandatesList() {
  const [status, setStatus] = useState('');
  const [creating, setCreating] = useState(false);
  const canManage = useCan('mandates:manage');
  const conns = useConnections();
  const filters = { status: status || undefined };
  const list = useCursorList<Mandate>(['mandates', 'list', filters], (c) => mandates.list({ ...filters, ...c }));
  return (
    <>
      <PageHeader
        title="Mandates"
        subtitle="Recurring payments your customers approved. Each stays with one provider."
        actions={
          canManage && (
            <Button variant="primary" onClick={() => setCreating(true)}>
              Create mandate
            </Button>
          )
        }
      />
      <div className="filters__form filters__form--inline" role="search" aria-label="Mandate filters">
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          placeholder="Any status"
          options={STATUSES.map((s) => ({ value: s, label: humanize(s) }))}
        />
      </div>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No mandates">Create one here or with POST /v1/mandates. The customer approves it once, then you can debit them.</EmptyState>}>
        <Table
          caption="Mandates"
          captionHidden
          rows={list.items}
          rowKey={(m) => m.id}
          columns={[
            { header: 'Mandate', cell: (m) => <Link to={`/mandates/${m.id}`} className="mono">{m.id}</Link> },
            { header: 'Status', cell: (m) => <StatusBadge status={m.status} /> },
            { header: 'Method', cell: (m) => humanize(m.method?.type) },
            { header: 'Limit', align: 'right', cell: (m) => <><Money amount={m.max_amount} currency={m.currency} /> ({m.amount_rule})</> },
            { header: 'Frequency', cell: (m) => humanize(m.frequency), priority: 'low' },
            { header: 'Customer', cell: (m) => <Link to={`/customers/${m.customer_id}`} className="mono">{m.customer_id}</Link>, priority: 'low' },
            { header: 'Connection', cell: (m) => conns.name(m.connection_id), priority: 'low' },
            { header: 'Created', cell: (m) => formatDateTime(m.created_at) },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
      <CreateMandate open={creating} onClose={() => setCreating(false)} />
    </>
  );
}

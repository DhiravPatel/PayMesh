import { useState } from 'react';
import { Link } from 'react-router-dom';
import { disputes } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Dispute } from '../../api/types';
import { DeadlineBadge, StatusBadge } from '../../components/Badge';
import { SelectField } from '../../components/Field';
import { Money, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';

const STATUSES = ['needs_response', 'warning_needs_response', 'under_review', 'won', 'lost', 'accepted', 'warning_closed'];
export const OPEN_DISPUTE = new Set(['needs_response', 'warning_needs_response']);

export default function DisputesList() {
  const [status, setStatus] = useState('');
  const filters = { status: status || undefined };
  const list = useCursorList<Dispute>(['disputes', 'list', filters], (c) => disputes.list({ ...filters, ...c }));
  return (
    <>
      <PageHeader title="Disputes" subtitle="Chargebacks and pre-dispute inquiries reported by providers. PayMesh never adjudicates disputes." />
      <div className="filters__form filters__form--inline" role="search" aria-label="Dispute filters">
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          placeholder="Any status"
          options={STATUSES.map((s) => ({ value: s, label: humanize(s) }))}
        />
      </div>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No disputes">Disputes appear when a provider reports one. In the sandbox, open one from a succeeded payment’s simulator page.</EmptyState>}>
        <Table
          caption="Disputes"
          captionHidden
          rows={list.items}
          rowKey={(d) => d.id}
          columns={[
            { header: 'Dispute', cell: (d) => <Link to={`/disputes/${d.id}`} className="mono">{d.id}</Link> },
            { header: 'Amount', align: 'right', cell: (d) => <Money amount={d.amount} currency={d.currency} /> },
            { header: 'Status', cell: (d) => <StatusBadge status={d.status} /> },
            {
              header: 'Evidence deadline',
              cell: (d) => (OPEN_DISPUTE.has(d.status) ? <DeadlineBadge dueBy={d.evidence_due_by} /> : formatDateTime(d.evidence_due_by)),
            },
            { header: 'Reason', cell: (d) => humanize(d.reason) },
            { header: 'Payment', cell: (d) => <Link to={`/payments/${d.payment_id}`} className="mono">{d.payment_id}</Link>, priority: 'low' },
            { header: 'Created', cell: (d) => formatDateTime(d.created_at), priority: 'low' },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

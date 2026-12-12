import { useState } from 'react';
import { Link } from 'react-router-dom';
import { refunds } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Refund } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { SelectField, TextField } from '../../components/Field';
import { Money, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { useCan } from '../../lib/permissions';

const STATUSES = ['pending', 'processing', 'succeeded', 'failed', 'unknown', 'cancelled'];

export default function RefundsList() {
  const canRefund = useCan('refunds:create');
  const [status, setStatus] = useState('');
  const [paymentId, setPaymentId] = useState('');
  const filters = { status: status || undefined, payment_id: paymentId.trim() || undefined };
  const list = useCursorList<Refund>(['refunds', 'list', filters], (c) => refunds.list({ ...filters, ...c }));

  return (
    <>
      <PageHeader
        title="Refunds"
        subtitle="Refund one payment from its detail page, or many with a file."
        actions={
          <>
            <Link to="/batches?type=refunds" className="btn btn--secondary">
              Batches
            </Link>
            {canRefund && (
              <Link to="/batches/new?type=refunds" className="btn btn--secondary">
                Bulk refund
              </Link>
            )}
          </>
        }
      />
      <div className="filters__form filters__form--inline" role="search" aria-label="Refund filters">
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          placeholder="Any status"
          options={STATUSES.map((s) => ({ value: s, label: humanize(s) }))}
        />
        <TextField label="Payment ID" placeholder="pay_…" value={paymentId} onChange={(e) => setPaymentId(e.target.value)} />
      </div>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No refunds found">Open a succeeded payment and choose Refund, or use POST /v1/refunds.</EmptyState>}>
        <Table
          caption="Refunds"
          captionHidden
          rows={list.items}
          rowKey={(r) => r.id}
          columns={[
            { header: 'Refund', cell: (r) => <Link to={`/refunds/${r.id}`} className="mono">{r.id}</Link> },
            { header: 'Amount', align: 'right', cell: (r) => <Money amount={r.amount} currency={r.currency} /> },
            { header: 'Status', cell: (r) => <StatusBadge status={r.status} /> },
            { header: 'Payment', cell: (r) => <Link to={`/payments/${r.payment_id}`} className="mono">{r.payment_id}</Link> },
            { header: 'Reason', cell: (r) => humanize(r.reason), priority: 'low' },
            { header: 'Origin', cell: (r) => humanize(r.origin), priority: 'low' },
            { header: 'Created', cell: (r) => formatDateTime(r.created_at) },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

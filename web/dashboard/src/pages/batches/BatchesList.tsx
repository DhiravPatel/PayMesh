import { useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { batches } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Batch, BatchType } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { SelectField } from '../../components/Field';
import { PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatDateTime, humanize } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { TYPE_LABELS } from './rows';

export const BATCH_STATUSES = ['pending', 'running', 'completed', 'cancelled'];

export const isRunning = (b: Pick<Batch, 'status'>) => b.status === 'pending' || b.status === 'running';
export const typeLabel = (type: string) => TYPE_LABELS[type as keyof typeof TYPE_LABELS] ?? humanize(type);

/** "40 of 42 created, 2 failed". */
export function batchProgress(b: Batch): string {
  const parts = [`${formatCount(b.created)} of ${formatCount(b.total)} created`];
  if (b.failed) parts.push(`${formatCount(b.failed)} failed`);
  if (b.skipped) parts.push(`${formatCount(b.skipped)} skipped`);
  return parts.join(', ');
}

export default function BatchesList() {
  const canLinks = useCan('payment_links:manage');
  const canRefund = useCan('refunds:create');
  const [params] = useSearchParams();
  const [type, setType] = useState(() => (TYPE_LABELS[params.get('type') as BatchType] ? params.get('type')! : ''));
  const [status, setStatus] = useState('');
  const filters = { type: type || undefined, status: status || undefined };
  const list = useCursorList<Batch>(['batches', 'list', filters], (c) => batches.list({ ...filters, ...c }), {
    refetchInterval: (page) => (page?.data.some(isRunning) ? 5000 : false),
  });

  return (
    <>
      <PageHeader
        title="Batches"
        subtitle="Payment links and refunds made from a file, many at once."
        actions={
          <>
            {canRefund && (
              <Link to="/batches/new?type=refunds" className="btn btn--secondary">
                Bulk refund
              </Link>
            )}
            {canLinks && (
              <Link to="/batches/new?type=payment_links" className="btn btn--primary">
                Bulk create links
              </Link>
            )}
          </>
        }
      />
      <div className="filters__form filters__form--inline" role="search" aria-label="Batch filters">
        <SelectField
          label="Type"
          value={type}
          onChange={(e) => setType(e.target.value)}
          placeholder="Any type"
          options={Object.entries(TYPE_LABELS).map(([value, label]) => ({ value, label }))}
        />
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          placeholder="Any status"
          options={BATCH_STATUSES.map((s) => ({ value: s, label: humanize(s) }))}
        />
      </div>
      <QueryState
        query={list}
        isEmpty={list.items.length === 0}
        empty={
          type || status ? (
            <EmptyState title="No batches match these filters">Try another type or status.</EmptyState>
          ) : (
            <EmptyState title="No batches">Upload a CSV file to create many payment links, or to refund many payments.</EmptyState>
          )
        }
      >
        <Table
          caption="Batches"
          captionHidden
          rows={list.items}
          rowKey={(b) => b.id}
          columns={[
            { header: 'Batch', cell: (b) => <Link to={`/batches/${b.id}`}>{b.name || <span className="mono">{b.id}</span>}</Link> },
            { header: 'Type', cell: (b) => typeLabel(b.type) },
            { header: 'Status', cell: (b) => <StatusBadge status={b.status} /> },
            { header: 'Rows', cell: batchProgress },
            { header: 'Created', cell: (b) => formatDateTime(b.created_at), priority: 'low' },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

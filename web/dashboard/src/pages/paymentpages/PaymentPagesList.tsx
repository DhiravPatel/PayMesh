import { useState } from 'react';
import { Link } from 'react-router-dom';
import { paymentPages } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { PaymentPage } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { SelectField } from '../../components/Field';
import { Mono, Money, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatDateTime, humanize } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { PAGE_STATUSES } from './pageDraft';

export default function PaymentPagesList() {
  const canManage = useCan('payment_links:manage');
  const [status, setStatus] = useState('');
  const filters = { status: status || undefined };
  const list = useCursorList<PaymentPage>(['payment_pages', 'list', filters], (c) => paymentPages.list({ ...filters, ...c }));
  const create = canManage && (
    <Link to="/payment-pages/new" className="btn btn--primary">
      Create payment page
    </Link>
  );

  return (
    <>
      <PageHeader title="Payment pages" subtitle="A public page where customers choose what to pay for. No website needed." actions={create} />
      <div className="filters__form filters__form--inline" role="search" aria-label="Payment page filters">
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          placeholder="Any status"
          options={PAGE_STATUSES.map((s) => ({ value: s, label: humanize(s) }))}
        />
      </div>
      <QueryState
        query={list}
        isEmpty={list.items.length === 0}
        empty={
          status ? (
            <EmptyState title="No payment pages with this status">Try another status.</EmptyState>
          ) : (
            <EmptyState title="No payment pages" action={create}>
              Sell tickets, take fees or collect donations: list what you offer, then share the page’s address.
            </EmptyState>
          )
        }
      >
        <Table
          caption="Payment pages"
          captionHidden
          rows={list.items}
          rowKey={(p) => p.id}
          columns={[
            {
              header: 'Page',
              cell: (p) => (
                <>
                  <Link to={`/payment-pages/${p.id}`}>{p.title}</Link>
                  <div className="muted">
                    <Mono>/page/{p.slug}</Mono>
                  </div>
                </>
              ),
            },
            { header: 'Status', cell: (p) => <StatusBadge status={p.status} /> },
            { header: 'Orders paid', align: 'right', cell: (p) => formatCount(p.orders_paid) },
            { header: 'Collected', align: 'right', cell: (p) => <Money amount={p.amount_paid} currency={p.currency} /> },
            { header: 'Created', cell: (p) => formatDateTime(p.created_at), priority: 'low' },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

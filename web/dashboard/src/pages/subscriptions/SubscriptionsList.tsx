import { useState } from 'react';
import { Link } from 'react-router-dom';
import { subscriptions } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Subscription } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { SelectField } from '../../components/Field';
import { Money, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { CreateSubscription } from './CreateSubscription';

const STATUSES = ['incomplete', 'active', 'past_due', 'unpaid', 'paused', 'cancelled', 'completed'];

export default function SubscriptionsList() {
  const [status, setStatus] = useState('');
  const [creating, setCreating] = useState(false);
  const canManage = useCan('mandates:manage');
  const filters = { status: status || undefined };
  const list = useCursorList<Subscription>(['subscriptions', 'list', filters], (c) => subscriptions.list({ ...filters, ...c }));
  return (
    <>
      <PageHeader
        title="Subscriptions"
        subtitle="Customers billed on a schedule. Failed payments are tried again."
        actions={
          <>
            <Link to="/subscriptions/plans" className="btn btn--secondary">
              Plans
            </Link>
            <Link to="/subscriptions/coupons" className="btn btn--secondary">
              Coupons
            </Link>
            <Link to="/subscriptions/revenue" className="btn btn--secondary">
              Revenue
            </Link>
            {canManage && (
              <Button variant="primary" onClick={() => setCreating(true)}>
                Create subscription
              </Button>
            )}
          </>
        }
      />
      <div className="filters__form filters__form--inline" role="search" aria-label="Subscription filters">
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          placeholder="Any status"
          options={STATUSES.map((s) => ({ value: s, label: humanize(s) }))}
        />
      </div>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No subscriptions">Create a plan and subscribe a customer. They approve once, then PayMesh bills them.</EmptyState>}>
        <Table
          caption="Subscriptions"
          captionHidden
          rows={list.items}
          rowKey={(s) => s.id}
          columns={[
            { header: 'Subscription', cell: (s) => <Link to={`/subscriptions/${s.id}`} className="mono">{s.id}</Link> },
            { header: 'Status', cell: (s) => <StatusBadge status={s.status} /> },
            {
              header: 'Plan',
              cell: (s) => (
                <>
                  {s.plan_name}
                  <div className="muted">{humanize(s.frequency)}</div>
                </>
              ),
            },
            { header: 'Amount', align: 'right', cell: (s) => <Money amount={s.amount} currency={s.currency} /> },
            { header: 'Next billing', cell: (s) => formatDateTime(s.next_billing_at) },
            { header: 'Customer', cell: (s) => <Link to={`/customers/${s.customer_id}`} className="mono">{s.customer_id}</Link>, priority: 'low' },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
      <CreateSubscription open={creating} onClose={() => setCreating(false)} />
    </>
  );
}

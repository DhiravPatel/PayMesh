import { useState } from 'react';
import { Link } from 'react-router-dom';
import { customers } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Customer } from '../../api/types';
import { Badge } from '../../components/Badge';
import { TextField } from '../../components/Field';
import { PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime } from '../../lib/format';
import { useCan } from '../../lib/permissions';

export default function CustomersList() {
  const [email, setEmail] = useState('');
  const [reference, setReference] = useState('');
  // Searching by exact e-mail needs the personal-data permission (the server refuses it otherwise).
  const canPii = useCan('customers:read_pii');
  const filters = { email: (canPii && email.trim()) || undefined, reference: reference.trim() || undefined };
  const list = useCursorList<Customer>(['customers', 'list', filters], (c) => customers.list({ ...filters, ...c }));
  return (
    <>
      <PageHeader title="Customers" subtitle="Contact details are masked unless your role has the customers:read_pii permission." />
      <div className="filters__form filters__form--inline" role="search" aria-label="Customer filters">
        {canPii && <TextField label="Email" type="email" value={email} onChange={(e) => setEmail(e.target.value)} />}
        <TextField label="Reference" value={reference} onChange={(e) => setReference(e.target.value)} />
      </div>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No customers found">Your server creates customers with POST /v1/customers, or with the customer field of a payment.</EmptyState>}>
        <Table
          caption="Customers"
          captionHidden
          rows={list.items}
          rowKey={(c) => c.id}
          columns={[
            { header: 'Customer', cell: (c) => <Link to={`/customers/${c.id}`} className="mono">{c.id}</Link> },
            { header: 'Name', cell: (c) => (c.anonymised ? <Badge tone="neutral">Anonymised</Badge> : (c.name ?? '—')) },
            { header: 'Email', cell: (c) => c.email ?? '—' },
            { header: 'Phone', cell: (c) => c.phone ?? '—', priority: 'low' },
            { header: 'Reference', cell: (c) => c.reference ?? '—', priority: 'low' },
            { header: 'Created', cell: (c) => formatDateTime(c.created_at) },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

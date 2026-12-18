import { useState } from 'react';
import { Link } from 'react-router-dom';
import { transferRecipients } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { TransferRecipient } from '../../api/types';
import { SelectField, TextField } from '../../components/Field';
import { Mono, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { useConnections } from '../../lib/queries';
import { RECIPIENT_STATUSES, RecipientStatusBadge, useCanManageRecipients } from './transfer';

export default function RecipientsList() {
  const canManage = useCanManageRecipients();
  const conns = useConnections();
  const [status, setStatus] = useState('');
  const [reference, setReference] = useState('');
  const filters = { status: status || undefined, reference: reference.trim() || undefined };
  const list = useCursorList<TransferRecipient>(['transfer_recipients', 'list', filters], (c) => transferRecipients.list({ ...filters, ...c }));
  const add = canManage && (
    <Link to="/transfers/recipients/new" className="btn btn--primary">
      Add recipient
    </Link>
  );
  const filtered = Boolean(filters.status || filters.reference);

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/transfers', label: 'Transfers' }}
        title="Recipients"
        subtitle="Accounts at the provider that payments can be transferred to, such as Razorpay Route linked accounts or Cashfree Easy Split vendors."
        actions={add}
      />
      <div className="filters__form filters__form--inline" role="search" aria-label="Recipient filters">
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          placeholder="Any status"
          options={RECIPIENT_STATUSES.map((s) => ({ value: s, label: humanize(s) }))}
        />
        <TextField label="Reference" hint="The exact reference" value={reference} onChange={(e) => setReference(e.target.value)} maxLength={64} spellCheck={false} />
      </div>
      <QueryState
        query={list}
        isEmpty={list.items.length === 0}
        empty={
          filtered ? (
            <EmptyState title="No recipients match these filters">Try another status or reference.</EmptyState>
          ) : (
            <EmptyState title="No recipients" action={add}>
              A recipient is a seller’s or partner’s account at your provider: for Razorpay, a Route linked account (acc_…), for Cashfree, an Easy Split
              vendor, that you open and verify at the provider. PayMesh keeps only its ID and your label; the seller’s KYC stays with the provider.
            </EmptyState>
          )
        }
      >
        <Table
          caption="Recipients"
          captionHidden
          rows={list.items}
          rowKey={(r) => r.id}
          columns={[
            {
              header: 'Recipient',
              cell: (r) => (
                <>
                  <Link to={`/transfers/recipients/${r.id}`}>{r.name}</Link>
                  {r.reference && (
                    <div className="muted">
                      <Mono>{r.reference}</Mono>
                    </div>
                  )}
                </>
              ),
            },
            { header: 'Provider account', cell: (r) => <Mono>{r.provider_account_id}</Mono> },
            { header: 'Status', cell: (r) => <RecipientStatusBadge status={r.status} /> },
            { header: 'Connection', cell: (r) => conns.name(r.connection_id), priority: 'low' },
            { header: 'Added', cell: (r) => formatDateTime(r.created_at), priority: 'low' },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

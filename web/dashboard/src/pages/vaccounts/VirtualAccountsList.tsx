import { useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { virtualAccounts } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { VirtualAccount } from '../../api/types';
import { SelectField, TextField } from '../../components/Field';
import { Mono, Money, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatDateTime } from '../../lib/format';
import { VAStatusBadge, VA_STATUSES, maskAccount, receiversText, statusLabel, useCanWriteVA } from './virtualAccount';

export default function VirtualAccountsList() {
  const canWrite = useCanWriteVA();
  const [params] = useSearchParams();
  const [status, setStatus] = useState('');
  const [customer, setCustomer] = useState(params.get('customer_id') ?? '');
  const [reference, setReference] = useState('');
  const customerId = customer.trim();
  const customerError = customerId && !/^cus_[0-9A-Za-z]+$/.test(customerId) ? 'A customer ID starts with cus_' : null;
  const filters = {
    status: status || undefined,
    customer_id: customerId && !customerError ? customerId : undefined,
    reference: reference.trim() || undefined,
  };
  // An account being opened at the provider becomes active (or failed) within a minute or two.
  const list = useCursorList<VirtualAccount>(['virtual_accounts', 'list', filters], (c) => virtualAccounts.list({ ...filters, ...c }), {
    refetchInterval: (page) => (page?.data.some((a) => a.status === 'creating') ? 10_000 : false),
  });
  const create = canWrite && (
    <Link to="/virtual-accounts/new" className="btn btn--primary">
      Open virtual account
    </Link>
  );
  const filtered = Boolean(status || filters.customer_id || filters.reference);

  return (
    <>
      <PageHeader
        title="Virtual accounts"
        subtitle="Account numbers and UPI IDs, one per customer, that customers pay into from their own bank."
        actions={create}
      />
      <div className="filters__form filters__form--inline" role="search" aria-label="Virtual account filters">
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          placeholder="Any status"
          options={VA_STATUSES.map((s) => ({ value: s, label: statusLabel(s) }))}
        />
        <TextField
          label="Customer"
          hint="A customer ID, cus_…"
          value={customer}
          onChange={(e) => setCustomer(e.target.value)}
          error={customerError}
          spellCheck={false}
          autoComplete="off"
        />
        <TextField label="Reference" hint="The exact reference" value={reference} onChange={(e) => setReference(e.target.value)} maxLength={64} spellCheck={false} />
      </div>
      <QueryState
        query={list}
        isEmpty={list.items.length === 0}
        empty={
          filtered ? (
            <EmptyState title="No virtual accounts match these filters">Try another status, customer or reference.</EmptyState>
          ) : (
            <EmptyState title="No virtual accounts" action={create}>
              A virtual account is an account number with its IFSC, or a UPI ID, that you give one customer. They pay into it from their own bank by NEFT,
              RTGS, IMPS or UPI, and each transfer is matched to them by the account it was sent to: no reference to type, no transfers to match by hand.
              It suits invoices, rent, fees and wholesale orders paid by bank transfer.
            </EmptyState>
          )
        }
      >
        <Table
          caption="Virtual accounts"
          captionHidden
          rows={list.items}
          rowKey={(a) => a.id}
          columns={[
            {
              header: 'Account',
              cell: (a) => (
                <>
                  <Link to={`/virtual-accounts/${a.id}`}>{a.name || <span className="mono">{a.id}</span>}</Link>
                  {a.reference && (
                    <div className="muted">
                      <Mono>{a.reference}</Mono>
                    </div>
                  )}
                </>
              ),
            },
            { header: 'Status', cell: (a) => <VAStatusBadge status={a.status} /> },
            { header: 'Receivers', cell: (a) => receiversText(a.receivers), priority: 'low' },
            {
              header: 'Pay to',
              cell: (a) =>
                a.bank_account || a.vpa ? (
                  <>
                    {a.bank_account && (
                      <div>
                        <Mono>{maskAccount(a.bank_account.account_number)}</Mono>
                        <span className="muted small"> {a.bank_account.ifsc}</span>
                      </div>
                    )}
                    {a.vpa && (
                      <div>
                        <Mono>{a.vpa}</Mono>
                      </div>
                    )}
                  </>
                ) : (
                  '—'
                ),
            },
            {
              header: 'Customer',
              cell: (a) => (a.customer_id ? <Link to={`/customers/${a.customer_id}`} className="mono">{a.customer_id}</Link> : '—'),
              priority: 'low',
            },
            {
              header: 'Received',
              align: 'right',
              cell: (a) => (
                <>
                  <Money amount={a.amount_received} currency={a.currency} />
                  <div className="muted small">
                    {formatCount(a.payments_count)} {a.payments_count === 1 ? 'credit' : 'credits'}
                  </div>
                </>
              ),
            },
            { header: 'Created', cell: (a) => formatDateTime(a.created_at), priority: 'low' },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

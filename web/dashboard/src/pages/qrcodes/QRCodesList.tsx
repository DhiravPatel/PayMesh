import { useState } from 'react';
import { Link } from 'react-router-dom';
import { qrCodes } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { QRCode } from '../../api/types';
import { SelectField, TextField } from '../../components/Field';
import { Mono, Money, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatDateTime, humanize } from '../../lib/format';
import { QRStatusBadge, QR_STATUSES, QR_USAGES, useCanWriteQR, usageLabel } from './qrCode';

export default function QRCodesList() {
  const canWrite = useCanWriteQR();
  const [status, setStatus] = useState('');
  const [usage, setUsage] = useState('');
  const [reference, setReference] = useState('');
  const filters = { status: status || undefined, usage: usage || undefined, reference: reference.trim() || undefined };
  // A code being made at the provider becomes active (or failed) within a minute or two.
  const list = useCursorList<QRCode>(['qr_codes', 'list', filters], (c) => qrCodes.list({ ...filters, ...c }), {
    refetchInterval: (page) => (page?.data.some((c) => c.status === 'creating') ? 10_000 : false),
  });
  const create = canWrite && (
    <Link to="/qr-codes/new" className="btn btn--primary">
      Create QR code
    </Link>
  );
  const filtered = Boolean(status || usage || reference.trim());

  return (
    <>
      <PageHeader title="QR codes" subtitle="UPI QR codes that customers scan with any UPI app to pay you." actions={create} />
      <div className="filters__form filters__form--inline" role="search" aria-label="QR code filters">
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          placeholder="Any status"
          options={QR_STATUSES.map((s) => ({ value: s, label: s === 'creating' ? 'Being made' : humanize(s) }))}
        />
        <SelectField
          label="Usage"
          value={usage}
          onChange={(e) => setUsage(e.target.value)}
          placeholder="Any usage"
          options={QR_USAGES.map((u) => ({ value: u, label: usageLabel(u) }))}
        />
        <TextField label="Reference" hint="The exact reference" value={reference} onChange={(e) => setReference(e.target.value)} maxLength={64} spellCheck={false} />
      </div>
      <QueryState
        query={list}
        isEmpty={list.items.length === 0}
        empty={
          filtered ? (
            <EmptyState title="No QR codes match these filters">Try another status, usage or reference.</EmptyState>
          ) : (
            <EmptyState title="No QR codes" action={create}>
              A UPI QR code takes payments without a checkout: print it at your counter, on an invoice or a delivery slip, and customers scan it with Google Pay,
              PhonePe, Paytm or their bank’s app. A multiple-use code takes any number of payments; a single-use code takes one payment of a fixed amount and closes.
            </EmptyState>
          )
        }
      >
        <Table
          caption="QR codes"
          captionHidden
          rows={list.items}
          rowKey={(c) => c.id}
          columns={[
            {
              header: 'Code',
              cell: (c) => (
                <>
                  <Link to={`/qr-codes/${c.id}`}>{c.name || <span className="mono">{c.id}</span>}</Link>
                  {c.reference && (
                    <div className="muted">
                      <Mono>{c.reference}</Mono>
                    </div>
                  )}
                </>
              ),
            },
            { header: 'Status', cell: (c) => <QRStatusBadge status={c.status} /> },
            { header: 'Usage', cell: (c) => usageLabel(c.usage) },
            {
              header: 'Amount',
              align: 'right',
              cell: (c) => (c.amount ? <Money amount={c.amount} currency={c.currency} /> : <>Customer chooses</>),
            },
            {
              header: 'Received',
              align: 'right',
              cell: (c) => (
                <>
                  <Money amount={c.amount_received} currency={c.currency} />
                  <div className="muted small">
                    {formatCount(c.payments_count)} {c.payments_count === 1 ? 'payment' : 'payments'}
                  </div>
                </>
              ),
            },
            { header: 'Created', cell: (c) => formatDateTime(c.created_at), priority: 'low' },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}


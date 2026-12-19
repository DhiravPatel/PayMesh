import { useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { transfers } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Transfer } from '../../api/types';
import { SelectField, TextField } from '../../components/Field';
import { PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { TRANSFER_STATUSES, transferStatusLabel, useRecipients } from './transfer';
import { TransfersTable } from './TransfersTable';

const PAYMENT_ID = /^pay_[0-9A-Za-z]+$/;

export default function TransfersList() {
  const [params] = useSearchParams();
  const recipients = useRecipients();
  const [status, setStatus] = useState('');
  const [recipient, setRecipient] = useState(params.get('recipient_id') ?? '');
  const [payment, setPayment] = useState(params.get('payment_id') ?? '');
  const paymentId = payment.trim();
  const paymentError = paymentId && !PAYMENT_ID.test(paymentId) ? 'A payment ID starts with pay_' : null;
  const filters = {
    status: status || undefined,
    recipient_id: recipient || undefined,
    payment_id: paymentId && !paymentError ? paymentId : undefined,
  };
  // A transfer the provider has not confirmed yet is looked for in the background.
  const list = useCursorList<Transfer>(['transfers', 'list', filters], (c) => transfers.list({ ...filters, ...c }), {
    refetchInterval: (page) => (page?.data.some((t) => t.status === 'creating') ? 10_000 : false),
  });
  const filtered = Boolean(filters.status || filters.recipient_id || filters.payment_id);

  return (
    <>
      <PageHeader
        title="Transfers"
        subtitle="Parts of captured payments sent on to sellers and partners: their recipient accounts at the provider."
        actions={
          <>
            <Link to="/transfers/statements" className="btn btn--secondary">
              Statements
            </Link>
            <Link to="/transfers/recipients" className="btn btn--secondary">
              Recipients
            </Link>
          </>
        }
      />
      <div className="filters__form filters__form--inline" role="search" aria-label="Transfer filters">
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          placeholder="Any status"
          options={TRANSFER_STATUSES.map((s) => ({ value: s, label: transferStatusLabel(s) }))}
        />
        <SelectField
          label="Recipient"
          value={recipient}
          onChange={(e) => setRecipient(e.target.value)}
          placeholder="Any recipient"
          options={[
            ...recipients.list.map((r) => ({ value: r.id, label: r.reference ? `${r.name} (${r.reference})` : r.name })),
            // A recipient from the address that is not among the loaded ones keeps its option.
            ...(recipient && !recipients.get(recipient) ? [{ value: recipient, label: recipient }] : []),
          ]}
        />
        <TextField
          label="Payment"
          hint="A payment ID, pay_…"
          value={payment}
          onChange={(e) => setPayment(e.target.value)}
          error={paymentError}
          spellCheck={false}
          autoComplete="off"
        />
      </div>
      <QueryState
        query={list}
        isEmpty={list.items.length === 0}
        empty={
          filtered ? (
            <EmptyState title="No transfers match these filters">Try another status, recipient or payment.</EmptyState>
          ) : (
            <EmptyState
              title="No transfers"
              action={
                <Link to="/transfers/recipients" className="btn btn--secondary">
                  Recipients
                </Link>
              }
            >
              A transfer sends part of a captured payment to a seller’s or partner’s account at the same provider (Razorpay Route, Cashfree Easy Split), and the rest stays
              with you as your commission. Add the recipients first, then open a succeeded payment and choose Transfer.
            </EmptyState>
          )
        }
      >
        <TransfersTable rows={list.items} recipientName={recipients.name} />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

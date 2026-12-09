import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { invoices } from '../../api/endpoints';
import type { Invoice, InvoiceParty } from '../../api/types';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { TextField } from '../../components/Field';
import { Callout, CopyButton, DescriptionList, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime } from '../../lib/format';
import { bpsToPercent, draftReason, formatAddress, formatDay } from '../../lib/invoices';
import { amountHelp, formatMoney, minorToDecimalString, parseMajorToMinor } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';
import { InvoiceForm } from './InvoiceForm';
import { InvoiceStatusBadge, invoiceName, kindLabel } from './parts';

function Party({ party }: { party?: InvoiceParty }) {
  if (!party || (!party.name && !party.tax_id && !party.address)) return <p className="muted">Not named on this document.</p>;
  return <DescriptionList items={[['Name', party.name || '—'], ['GSTIN or tax number', party.tax_id ? <Mono>{party.tax_id}</Mono> : '—'], ['Address', formatAddress(party.address)]]} />;
}

/** Credit note for money returned outside PayMesh (POST /v1/invoices/{id}/credit_notes). */
function CreditNoteDialog({ invoice, open, onClose }: { invoice: Invoice; open: boolean; onClose: () => void }) {
  const left = invoice.amount - invoice.amount_credited;
  const [amount, setAmount] = useState('');
  const [reason, setReason] = useState('');
  const [errors, setErrors] = useState<{ amount?: string; reason?: string }>({});
  const create = useApiMutation({
    fn: (body: { amount: number; reason: string }, key) => invoices.creditNote(invoice.id, body, key),
    invalidate: [['invoices']],
    silentError: true,
    successMessage: (cn: Invoice) => `Credit note ${cn.number ?? ''} issued.`,
    onSuccess: () => {
      setAmount('');
      setReason('');
      onClose();
    },
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const minor = parseMajorToMinor(amount, invoice.currency);
    const err = {
      amount: minor === null || minor <= 0 ? amountHelp(invoice.currency) : minor > left ? `At most ${formatMoney(left, invoice.currency)} is left to credit.` : undefined,
      reason: !reason.trim() || reason.length > 200 ? 'Say why, in up to 200 characters.' : undefined,
    };
    setErrors(err);
    if (!err.amount && !err.reason) create.mutate({ amount: minor!, reason: reason.trim() });
  };
  return (
    <Dialog open={open} onClose={onClose} title="Issue credit note" busy={create.isPending} error={create.error}>
      <form className="form" onSubmit={submit} noValidate aria-label="Issue credit note">
        <p>
          Refunds made in PayMesh get their credit notes automatically. Issue one here only for money you returned another way, such as a bank
          transfer. It is numbered at once and cannot be changed or deleted.
        </p>
        <TextField
          label="Amount, tax included"
          hint={`Up to ${formatMoney(left, invoice.currency)}.`}
          inputMode="decimal"
          placeholder={minorToDecimalString(left, invoice.currency)}
          value={amount}
          onChange={(e) => setAmount(e.target.value)}
          error={errors.amount}
          required
        />
        <TextField label="Reason" hint="Printed on the credit note." value={reason} onChange={(e) => setReason(e.target.value)} error={errors.reason} maxLength={200} required />
        <div className="form-actions">
          <Button onClick={onClose} disabled={create.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={create.isPending}>
            Issue credit note
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

export default function InvoiceDetail() {
  const { id = '' } = useParams();
  const canPii = useCan('customers:read_pii');
  const canComplete = useCan('payments:manage');
  const canCredit = useCan('payments:manage');
  const [showPii, setShowPii] = useState(false);
  const [completing, setCompleting] = useState(false);
  const [crediting, setCrediting] = useState(false);
  const q = useQuery({ queryKey: ['invoices', 'detail', id, showPii], queryFn: () => invoices.get(id, showPii), placeholderData: (prev) => prev });
  const i = q.data;
  const isInvoice = i?.kind === 'invoice';
  const notes = useQuery({
    queryKey: ['invoices', 'credit-notes', id],
    queryFn: () => invoices.list({ invoice_id: id, limit: 100 }),
    enabled: isInvoice && i?.status === 'issued',
  });

  if (q.isPending) return <Loading label="Loading invoice…" />;
  if (!i) return <ErrorState error={q.error} onRetry={() => void q.refetch()} title="Could not load invoice" />;
  const issued = i.status === 'issued';
  const left = i.amount - i.amount_credited;

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/invoices', label: 'Invoices' }}
        title={
          <>
            {invoiceName(i)} <InvoiceStatusBadge status={i.status} />
          </>
        }
        subtitle={<Mono>{i.id}</Mono>}
        actions={
          <>
            {!issued && isInvoice && canComplete && (
              <Button variant="primary" onClick={() => setCompleting(true)}>
                Complete invoice
              </Button>
            )}
            {issued && isInvoice && canCredit && left > 0 && <Button onClick={() => setCrediting(true)}>Issue credit note</Button>}
          </>
        }
      />
      {!issued && (
        <Callout tone="warning">
          <strong>Draft.</strong> {draftReason(i.draft_reason)} The customer can complete it from the invoice link
          {canComplete ? ', or you can with “Complete invoice”' : ''}. It gets its number when it is issued.
        </Callout>
      )}

      <Section title={kindLabel(i.kind)} id="invoice-summary">
        <DescriptionList
          items={[
            ['Number', i.number ? <Mono>{i.number}</Mono> : 'Given when issued'],
            ['Issue date', formatDay(i.issue_date)],
            ['Amount, tax included', <Money key="a" amount={i.amount} currency={i.currency} />],
            issued ? ['Taxable value', <Money key="t" amount={i.taxable_amount} currency={i.currency} />] : null,
            issued ? ['Tax', <Money key="x" amount={i.tax_amount} currency={i.currency} />] : null,
            isInvoice && i.amount_credited > 0 ? ['Credited', <Money key="c" amount={i.amount_credited} currency={i.currency} />] : null,
            i.invoice_id ? ['Credit note for', <Link key="o" to={`/invoices/${i.invoice_id}`} className="mono">{i.invoice_id}</Link>] : null,
            i.refund_id ? ['Refund', <Link key="r" to={`/refunds/${i.refund_id}`} className="mono">{i.refund_id}</Link>] : null,
            i.reason ? ['Reason', i.reason === 'refund' ? 'Refund' : i.reason] : null,
            ['Payment', <Link key="p" to={`/payments/${i.payment_id}`} className="mono">{i.payment_id}</Link>],
            i.order_id ? ['Order', i.order_id] : null,
            i.customer_id ? ['Customer', <Link key="cu" to={`/customers/${i.customer_id}`} className="mono">{i.customer_id}</Link>] : null,
            i.place_of_supply ? ['Place of supply', `${i.place_of_supply.code} ${i.place_of_supply.name}`] : null,
            i.note ? ['Note', <span key="n" style={{ whiteSpace: 'pre-line' }}>{i.note}</span>] : null,
            ['Created', formatDateTime(i.created_at)],
          ]}
        />
      </Section>

      {i.url && (
        <Section title="Customer’s page" id="invoice-link">
          <p>
            The customer can view and print the {kindLabel(i.kind).toLowerCase()} here{issued ? '' : ', and complete the draft'}. Anyone with the
            link can open it.
          </p>
          <div className="secret-box">
            <span className="mono break">{i.url}</span>
            <CopyButton value={i.url} label="Copy link" />
            <a className="btn btn--secondary btn--sm" href={i.url} target="_blank" rel="noreferrer noopener">
              Open<span className="sr-only"> the customer’s page (new tab)</span>
            </a>
          </div>
        </Section>
      )}

      {issued && (
        <Section title="Lines and taxes" id="invoice-lines">
          <Table
            caption="Lines"
            captionHidden
            rows={i.lines}
            rowKey={(_, n) => String(n)}
            columns={[
              { header: 'Description', cell: (l) => l.description },
              { header: 'HSN/SAC', cell: (l) => l.code || '—', priority: 'low' },
              { header: 'Quantity', align: 'right', cell: (l) => `${l.quantity}${l.unit ? ` ${l.unit}` : ''}` },
              { header: 'Rate', align: 'right', cell: (l) => `${bpsToPercent(l.tax_rate)}%` },
              { header: 'Taxable value', align: 'right', cell: (l) => <Money amount={l.taxable_amount} currency={i.currency} /> },
              { header: 'Tax', align: 'right', cell: (l) => <Money amount={l.tax_amount} currency={i.currency} /> },
              { header: 'Amount', align: 'right', cell: (l) => <Money amount={l.amount} currency={i.currency} /> },
            ]}
          />
          {i.taxes.length === 0 ? (
            <p className="muted">No tax is charged on this document.</p>
          ) : (
            <Table
              caption="Taxes"
              rows={i.taxes}
              rowKey={(t) => `${t.name}-${t.rate}`}
              columns={[
                { header: 'Tax', cell: (t) => t.name },
                { header: 'Rate', align: 'right', cell: (t) => `${t.rate}%` },
                { header: 'Amount', align: 'right', cell: (t) => <Money amount={t.amount} currency={i.currency} /> },
              ]}
            />
          )}
        </Section>
      )}
      {!i.url && canPii && (
        <Section title="Customer’s page" id="invoice-link">
          <p className="muted">
            The customer’s page shows the buyer’s details{issued ? '' : ' and lets them complete the draft'}, so its link is shown only on request,
            which is recorded in the audit log.
          </p>
          <Button size="sm" loading={q.isPlaceholderData} onClick={() => setShowPii(true)}>
            Show the link
          </Button>
        </Section>
      )}

      {issued && (
        <Section title="Seller" id="invoice-seller">
          <Party party={i.seller} />
        </Section>
      )}
      {issued && (
        <Section
          title="Buyer"
          id="invoice-buyer"
          actions={
            canPii &&
            i.buyer && (
              <Button size="sm" aria-pressed={showPii} loading={q.isPlaceholderData} onClick={() => setShowPii(!showPii)}>
                {showPii ? 'Hide buyer details' : 'Show buyer details'}
              </Button>
            )
          }
        >
          {!showPii && i.buyer && (
            <p className="muted small">
              Masked.{canPii ? ' Showing the details is recorded in the audit log.' : ' Your role cannot see customers’ personal data.'}
            </p>
          )}
          <Party party={i.buyer} />
        </Section>
      )}

      {isInvoice && issued && (
        <Section title="Credit notes" id="invoice-credit-notes">
          <p className="muted small">Refunds made in PayMesh get their credit notes automatically.</p>
          <QueryState query={notes} isEmpty={(notes.data?.data.length ?? 0) === 0} empty={<EmptyState title="No credit notes" />}>
            <Table
              caption="Credit notes"
              captionHidden
              rows={notes.data?.data ?? []}
              rowKey={(n) => n.id}
              columns={[
                { header: 'Number', cell: (n) => <Link to={`/invoices/${n.id}`} className="mono">{n.number || n.id}</Link> },
                { header: 'Amount', align: 'right', cell: (n) => <Money amount={n.amount} currency={n.currency} /> },
                { header: 'Reason', cell: (n) => (n.refund_id ? <Link to={`/refunds/${n.refund_id}`}>Refund</Link> : n.reason || '—') },
                { header: 'Issued', cell: (n) => formatDay(n.issue_date) },
              ]}
            />
          </QueryState>
        </Section>
      )}

      {isInvoice && canComplete && (
        <InvoiceForm open={completing} onClose={() => setCompleting(false)} payment={{ id: i.payment_id, amount_captured: i.amount, currency: i.currency }} draft={i} />
      )}
      {issued && isInvoice && <CreditNoteDialog invoice={i} open={crediting} onClose={() => setCrediting(false)} />}
    </>
  );
}

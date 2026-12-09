import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { invoices } from '../../api/endpoints';
import type { Payment } from '../../api/types';
import { Button } from '../../components/Button';
import { Money, Section } from '../../components/Misc';
import { draftReason, formatDay } from '../../lib/invoices';
import { useCan } from '../../lib/permissions';
import { useTenant } from '../../lib/queries';
import { InvoiceForm } from './InvoiceForm';
import { InvoiceStatusBadge, invoiceName } from './parts';

/** The invoice of a succeeded payment: a link to it, or the way to make it. */
export function PaymentInvoice({ payment: p }: { payment: Payment }) {
  const canCreate = useCan('payments:manage');
  const canSetUp = useCan('users:manage');
  const tenant = useTenant();
  const [open, setOpen] = useState(false);
  const q = useQuery({
    queryKey: ['invoices', 'by-payment', p.id],
    queryFn: () => invoices.list({ payment_id: p.id, kind: 'invoice', limit: 1 }),
  });
  const inv = q.data?.data[0];
  const setUp = Boolean(tenant.data?.settings?.invoicing);
  const refundedInFull = p.amount_refunded >= p.amount_captured;
  const canMake = canCreate && setUp && !refundedInFull && (!inv || inv.status === 'draft');

  let body;
  if (q.isPending) body = <p className="muted">Loading…</p>;
  else if (q.isError)
    body = (
      <p className="muted">
        Could not load the invoice.{' '}
        <Button size="sm" onClick={() => void q.refetch()}>
          Retry
        </Button>
      </p>
    );
  else if (inv)
    body = (
      <>
        <p>
          <Link to={`/invoices/${inv.id}`}>{invoiceName(inv)}</Link> <InvoiceStatusBadge status={inv.status} />{' '}
          {inv.status === 'issued' ? (
            <>
              issued {formatDay(inv.issue_date)}, tax <Money amount={inv.tax_amount} currency={inv.currency} />
            </>
          ) : null}
        </p>
        {inv.status === 'draft' && (
          <p className="muted small">
            {draftReason(inv.draft_reason)} The customer can complete it from the invoice link{canMake ? ', or you can here' : ''}.
          </p>
        )}
      </>
    );
  else
    body = (
      <p className="muted">
        No invoice yet.
        {!setUp && tenant.isSuccess && (canSetUp ? <> Set up invoicing in <Link to="/settings/tenant#invoicing">Settings</Link> first.</> : ' Invoicing is not set up for this account.')}
        {setUp && refundedInFull && ' The payment was refunded in full, so it gets none.'}
      </p>
    );

  return (
    <Section
      title="Invoice"
      id="pay-invoice"
      actions={
        canMake &&
        q.isSuccess && (
          <Button size="sm" variant={inv ? 'primary' : 'secondary'} onClick={() => setOpen(true)}>
            {inv ? 'Complete invoice' : 'Create invoice'}
          </Button>
        )
      }
    >
      {body}
      {canCreate && setUp && <InvoiceForm open={open} onClose={() => setOpen(false)} payment={p} draft={inv} />}
    </Section>
  );
}

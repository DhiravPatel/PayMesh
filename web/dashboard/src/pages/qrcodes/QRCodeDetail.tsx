import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { payments, qrCodes } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Payment, QRCode, QRCodeTestPaymentRequest } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { TextField } from '../../components/Field';
import { Callout, CopyButton, DescriptionList, JsonViewer, Mono, Money, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime } from '../../lib/format';
import { amountHelp, formatMoney, parseMajorToMinor } from '../../lib/money';
import { useConnections } from '../../lib/queries';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { CLOSE_REASONS, QRStatusBadge, amountOf, receivedText, safeHttpsUrl, svgDataUrl, useCanWriteQR, usageLabel } from './qrCode';

/** How long the page looks for the payment of a simulated scan (the sandbox's webhook is processed in the background). */
const WATCH_MS = 30_000;

export default function QRCodeDetail() {
  const { id = '' } = useParams();
  const { environment } = useSession();
  const canWrite = useCanWriteQR();
  const conns = useConnections();
  const qc = useQueryClient();
  const [dialog, setDialog] = useState<null | 'close' | 'pay'>(null);
  // After a simulated payment: the count it started from, and until when to look for the payment.
  const [watch, setWatch] = useState<{ from: number; until: number } | null>(null);
  const q = useQuery({
    queryKey: ['qr_codes', 'detail', id],
    queryFn: () => qrCodes.get(id),
    // A code being made at the provider is confirmed (or refused) within a minute or two.
    refetchInterval: (query) => {
      const c = query.state.data;
      if (c?.status === 'creating') return 5000;
      if (watch && Date.now() < watch.until) return 2000;
      return false;
    },
  });
  const paid = useCursorList<Payment>(['payments', 'of_qr_code', id], (c) => payments.list({ ...c, qr_code_id: id }), { enabled: q.isSuccess });

  const count = q.data?.payments_count;
  useEffect(() => {
    if (!watch || count === undefined || count <= watch.from) return;
    setWatch(null);
    void qc.invalidateQueries({ queryKey: ['payments', 'of_qr_code', id] });
  }, [watch, count, qc, id]);

  const close = useApiMutation({
    fn: (_: void, key) => qrCodes.close(id, key),
    invalidate: [['qr_codes']],
    silentError: true,
    successMessage: 'QR code closed.',
  });

  if (q.isPending) return <Loading label="Loading QR code…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const c = q.data;
  const active = c.status === 'active';
  const canSimulate = canWrite && active && environment === 'test' && c.provider === 'sandbox';

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/qr-codes', label: 'QR codes' }}
        title={
          <>
            {c.name || amountOf(c)} <QRStatusBadge status={c.status} />
          </>
        }
        subtitle={<Mono>{c.id}</Mono>}
        actions={
          canWrite &&
          active && (
            <>
              {canSimulate && (
                <Button variant="primary" onClick={() => setDialog('pay')}>
                  Simulate a payment
                </Button>
              )}
              <Button variant="danger" onClick={() => setDialog('close')}>
                Close code
              </Button>
            </>
          )
        }
      />
      {c.status === 'creating' && (
        <Callout tone="warning">
          The provider has not confirmed this code yet. PayMesh asks again for a minute or two; this page refreshes by itself. Do not print it until it is
          active.
        </Callout>
      )}
      {c.status === 'failed' && (
        <Callout tone="danger">
          The provider refused this code{c.failure_message ? <>: {c.failure_message}</> : '.'} Customers cannot pay with it. Make a new code once the
          provider’s problem is fixed.
        </Callout>
      )}
      {c.status === 'closed' && (
        <Callout>This code is closed and takes no more payments, also from printed copies.</Callout>
      )}
      {(active || c.status === 'closed') && <CodeImage code={c} />}
      <Section title="Details" id="qr-details">
        <DescriptionList
          items={[
            ['Status', <QRStatusBadge key="s" status={c.status} />],
            ['Usage', usageLabel(c.usage)],
            ['Amount', c.amount ? formatMoney(c.amount, c.currency) : `Chosen by the customer (${c.currency})`],
            ['Received', receivedText(c)],
            ['Name', c.name || '—'],
            ['Description', c.description || '—'],
            ['Reference', c.reference ? <Mono key="r">{c.reference}</Mono> : '—'],
            c.customer_id ? ['Customer', <Link key="cu" to={`/customers/${c.customer_id}`}>{c.customer_id}</Link>] : null,
            ['Connection', <Link key="cn" to={`/providers/${c.connection_id}`}>{conns.name(c.connection_id)}</Link>],
            ['Provider', c.provider || '—'],
            ['Expires', c.expires_at ? formatDateTime(c.expires_at) : 'Never'],
            c.closed_at ? ['Closed', formatDateTime(c.closed_at)] : null,
            c.close_reason ? ['Why it closed', CLOSE_REASONS[c.close_reason] ?? c.close_reason] : null,
            c.failure_message ? ['Provider’s answer', c.failure_message] : null,
            ['Created', formatDateTime(c.created_at)],
          ]}
        />
        {c.upi_uri && (
          <>
            <p className="field__label">UPI address the code encodes</p>
            <div className="secret-box">
              <span className="mono break">{c.upi_uri}</span>
              <CopyButton value={c.upi_uri} label="Copy UPI address" />
            </div>
          </>
        )}
        {Object.keys(c.metadata ?? {}).length > 0 && <JsonViewer value={c.metadata} label="Metadata" collapsed />}
      </Section>
      <Section title="Payments" id="qr-payments">
        {watch && (
          <p className="muted small" role="status">
            Waiting for the simulated payment…
          </p>
        )}
        <QueryState query={paid} isEmpty={paid.items.length === 0} empty={<EmptyState title="No payments yet">Payments made with this code appear here.</EmptyState>}>
          <Table
            caption="Payments made with this code"
            captionHidden
            rows={paid.items}
            rowKey={(p) => p.id}
            columns={[
              { header: 'Payment', cell: (p) => <Link to={`/payments/${p.id}`} className="mono">{p.id}</Link> },
              { header: 'Amount', align: 'right', cell: (p) => <Money amount={p.amount} currency={p.currency} /> },
              { header: 'Status', cell: (p) => <StatusBadge status={p.status} /> },
              { header: 'Created', cell: (p) => formatDateTime(p.created_at), priority: 'low' },
            ]}
          />
          <Pagination page={paid.page} hasPrev={paid.hasPrev} hasNext={paid.hasNext} onPrev={paid.prev} onNext={paid.next} isFetching={paid.isFetching} />
        </QueryState>
      </Section>
      <ConfirmDialog
        open={dialog === 'close'}
        onClose={() => setDialog(null)}
        title="Close QR code"
        confirmLabel="Close code"
        onConfirm={() => close.mutateAsync()}
        effect={
          <p>
            The code takes no more payments. <strong>Printed copies stop working</strong>: customers who scan them cannot pay. A closed code cannot be opened
            again; make a new one instead.
          </p>
        }
      />
      {canSimulate && (
        <SimulatePayment
          open={dialog === 'pay'}
          onClose={() => setDialog(null)}
          code={c}
          onPaid={() => setWatch({ from: c.payments_count, until: Date.now() + WATCH_MS })}
        />
      )}
    </>
  );
}

/** The image of the code, with Download and Print. */
function CodeImage({ code: c }: { code: QRCode }) {
  const src = svgDataUrl(c.svg);
  const providerImage = safeHttpsUrl(c.image_url);
  const label = c.name || (c.amount ? formatMoney(c.amount, c.currency) : 'Pay with any UPI app');

  const print = () => {
    // Only the code is printed (see .print-qr in styles.css).
    const root = document.documentElement;
    const done = () => {
      root.classList.remove('print-qr');
      window.removeEventListener('afterprint', done);
    };
    root.classList.add('print-qr');
    window.addEventListener('afterprint', done);
    window.print();
  };

  if (!src) {
    if (!providerImage) return null;
    // The dashboard's content security policy shows images of this site only, so the provider's image opens at the provider.
    return (
      <Section title="Code" id="qr-code">
        <p>
          The provider hosts the image of this code.{' '}
          <a href={providerImage} target="_blank" rel="noopener noreferrer">
            Open the code’s image at {c.provider ? c.provider.charAt(0).toUpperCase() + c.provider.slice(1) : 'the provider'}
          </a>{' '}
          to download or print it.
        </p>
        <p className="muted small">Print it at least 3 cm wide.</p>
      </Section>
    );
  }
  return (
    <Section
      title="Code"
      id="qr-code"
      actions={
        <>
          <a href={src} download={`${c.reference || c.id}.svg`} className="btn btn--secondary btn--sm">
            Download (SVG)
          </a>
          <Button size="sm" onClick={print}>
            Print
          </Button>
        </>
      }
    >
      <figure className="qr-print">
        <img src={src} alt={`UPI QR code${c.name ? ` ${c.name}` : ''}: scan it with a UPI app to pay`} width={220} height={220} className="qr" />
        <figcaption>
          <strong>{label}</strong>
          {c.name && <div>{c.amount ? formatMoney(c.amount, c.currency) : 'Enter the amount in your UPI app'}</div>}
          <div className="muted small">Scan with any UPI app</div>
        </figcaption>
      </figure>
      {providerImage && (
        <p className="muted small">
          The provider’s own image:{' '}
          <a href={providerImage} target="_blank" rel="noopener noreferrer">
            open it
          </a>
          .
        </p>
      )}
      <p className="muted small">Print it at least 3 cm wide.{c.status === 'closed' ? ' This code is closed: do not print it.' : ''}</p>
    </Section>
  );
}

/** Pays a sandbox code as a customer scanning it would (test mode). */
function SimulatePayment({ open, onClose, code: c, onPaid }: { open: boolean; onClose: () => void; code: QRCode; onPaid: () => void }) {
  const [amount, setAmount] = useState('');
  const [tried, setTried] = useState(false);
  const pay = useApiMutation({
    fn: (body: QRCodeTestPaymentRequest, key) => qrCodes.testPayment(c.id, body, key),
    invalidate: [['qr_codes'], ['payments']],
    silentError: true,
    successMessage: 'Test payment made. It appears under Payments in a moment.',
    onSuccess: () => {
      onPaid();
      setAmount('');
      setTried(false);
      onClose();
    },
  });
  const needsAmount = !c.amount;
  const minor = needsAmount && amount.trim() ? parseMajorToMinor(amount, c.currency) : null;
  const error = needsAmount && tried && !minor ? amountHelp(c.currency) : null;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    if (needsAmount && !minor) return;
    pay.mutate(needsAmount ? { amount: minor! } : {});
  };

  return (
    <Dialog open={open} onClose={onClose} title="Simulate a payment" busy={pay.isPending} error={pay.error}>
      <form className="form" onSubmit={submit} noValidate aria-label="Simulate a payment">
        <p>
          The sandbox pays this code as a customer scanning it would, and sends its webhook. No money moves.
          {c.amount ? <> The code’s fixed amount, {formatMoney(c.amount, c.currency)}, is paid.</> : null}
          {c.usage === 'single_use' ? ' A single-use code closes with this payment.' : ''}
        </p>
        {needsAmount && (
          <TextField
            label="Amount"
            inputMode="decimal"
            value={amount}
            onChange={(e) => setAmount(e.target.value)}
            hint={minor ? formatMoney(minor, c.currency) : 'The customer types the amount for this code.'}
            error={error}
            required
            autoFocus
          />
        )}
        <div className="form-actions">
          <Button onClick={onClose} disabled={pay.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={pay.isPending}>
            {c.amount || minor ? `Pay ${formatMoney(c.amount ?? minor, c.currency)}` : 'Pay'}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { paymentPages } from '../../api/endpoints';
import type { PaymentPage, PaymentPageItem } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { Callout, CopyButton, DescriptionList, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { ErrorState, Loading } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatDateTime, humanize } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';
import { choiceRange } from '../links/linkForm';
import { planShareText } from '../transfers/plan';
import { SplitPlanSection } from '../transfers/SplitPlanSection';
import { useRecipients } from '../transfers/transfer';
import { PageOrders } from './PageOrders';
import { CONTACTS } from './pageDraft';
import { DEFAULT_BUTTON_TEXT, PAY_BUTTON_STYLE, payButtonHtml } from './payButton';

/** "12 of 20", with a note when nothing is left; "No limit" without a stock. */
function stockOf(it: PaymentPageItem): string {
  if (it.stock === null || it.stock === undefined) return 'No limit';
  const left = it.stock - it.sold;
  return left > 0 ? `${formatCount(left)} of ${formatCount(it.stock)} left` : 'Sold out';
}

/** "Name, e-mail and phone (optional)". */
function asksFor(p: PaymentPage): string {
  const parts = CONTACTS.filter((c) => (p.customer_fields[c.key] ?? 'off') !== 'off').map((c) => `${c.label}${p.customer_fields[c.key] === 'optional' ? ' (optional)' : ''}`);
  return parts.length ? parts.join(', ') : 'Nothing';
}

export default function PaymentPageDetail() {
  const { id = '' } = useParams();
  const canManage = useCan('payment_links:manage');
  const [deactivating, setDeactivating] = useState(false);
  const q = useQuery({ queryKey: ['payment_pages', 'detail', id], queryFn: () => paymentPages.get(id) });
  const ownSplits = q.data?.items.some((it) => it.transfers?.length) ?? false;
  const recipients = useRecipients(ownSplits);
  const deactivate = useApiMutation({
    fn: (_: void, key) => paymentPages.deactivate(id, key),
    invalidate: [['payment_pages']],
    silentError: true,
    successMessage: 'Payment page deactivated.',
  });
  const activate = useApiMutation({
    fn: (_: void, key) => paymentPages.activate(id, key),
    invalidate: [['payment_pages']],
    successMessage: 'Payment page activated.',
  });

  if (q.isPending) return <Loading label="Loading payment page…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const p = q.data;
  const buttonText = p.button_text || DEFAULT_BUTTON_TEXT;
  const code = payButtonHtml(p.url, buttonText);
  const qr = p.qr_code ? `data:image/svg+xml,${encodeURIComponent(p.qr_code)}` : null;

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/payment-pages', label: 'Payment pages' }}
        title={
          <>
            {p.title} <StatusBadge status={p.status} />
          </>
        }
        subtitle={<Mono>{p.id}</Mono>}
        actions={
          canManage && (
            <>
              <Link to={`/payment-pages/${p.id}/edit`} className="btn btn--secondary">
                Edit
              </Link>
              {p.status === 'active' && (
                <Button variant="danger" onClick={() => setDeactivating(true)}>
                  Deactivate
                </Button>
              )}
              {p.status === 'inactive' && (
                <Button variant="primary" onClick={() => activate.mutate()} loading={activate.isPending}>
                  Activate
                </Button>
              )}
            </>
          )
        }
      />
      <Section title="Share" id="page-share">
        {p.status !== 'active' && (
          <Callout tone="warning">
            <p>
              This page takes no payments: {p.status === 'expired' ? 'its closing date has passed. Edit it to choose a later one.' : 'it was deactivated.'}
            </p>
          </Callout>
        )}
        <div className="secret-box">
          <span className="mono break">{p.url}</span>
          <CopyButton value={p.url} label="Copy link" />
          <a className="btn btn--secondary btn--sm" href={p.url} target="_blank" rel="noreferrer noopener">
            Open<span className="sr-only"> the page in a new tab</span>
          </a>
        </div>
        {qr && (
          <p>
            <img src={qr} alt="QR code that opens this payment page" width={200} height={200} className="qr" />
            <br />
            <a href={qr} download={`${p.slug}.svg`}>
              Download QR code
            </a>
          </p>
        )}
      </Section>
      <Section title="Payment button" id="page-pay-button">
        <p className="muted small">Put this code on any website. It shows a button that opens this page, and needs no JavaScript.</p>
        <pre className="first-payment__code" aria-label="HTML code of the button">
          {code}
        </pre>
        <div className="pay-button">
          <CopyButton value={code} label="Copy code" />
          <span className="muted small">Preview:</span>
          <a href={p.url} style={PAY_BUTTON_STYLE} target="_blank" rel="noreferrer noopener">
            {buttonText}
          </a>
        </div>
      </Section>
      <Section title="Items" id="page-items">
        <Table
          caption="Items of this page"
          captionHidden
          rows={p.items}
          rowKey={(it) => it.id}
          columns={[
            {
              header: 'Item',
              cell: (it) => (
                <>
                  {it.name}
                  {it.required && <span className="muted"> (required)</span>}
                  {it.description && <div className="muted small">{it.description}</div>}
                </>
              ),
            },
            {
              header: 'Price',
              align: 'right',
              cell: (it) =>
                it.amount_type === 'customer_choice' ? (
                  <>
                    Customer chooses
                    <div className="muted small">
                      {choiceRange({ min_amount: it.min_amount, max_amount: it.max_amount, currency: p.currency }) ?? `Suggested ${formatMoney(it.amount, p.currency)}`}
                    </div>
                  </>
                ) : (
                  <Money amount={it.amount} currency={p.currency} />
                ),
            },
            { header: 'Most per order', align: 'right', cell: (it) => it.max_quantity, priority: 'low' },
            { header: 'Sold', align: 'right', cell: (it) => formatCount(it.sold) },
            { header: 'Stock', align: 'right', cell: stockOf },
            ...(ownSplits
              ? [
                  {
                    header: 'Split',
                    cell: (it: PaymentPageItem) =>
                      it.transfers?.length
                        ? it.transfers.map((t, i) => (
                            <div key={i}>
                              {planShareText(t, p.currency)} to <Link to={`/transfers/recipients/${t.recipient_id}`}>{recipients.name(t.recipient_id)}</Link>
                              {t.on_hold && <span className="muted"> (on hold)</span>}
                            </div>
                          ))
                        : p.transfers?.length
                          ? 'As the page'
                          : '—',
                  },
                ]
              : []),
          ]}
        />
      </Section>
      <Section title="Details" id="page-details">
        <DescriptionList
          items={[
            ['Orders paid', formatCount(p.orders_paid)],
            ['Collected', formatMoney(p.amount_paid, p.currency)],
            ['Closes', p.expires_at ? formatDateTime(p.expires_at) : 'Never'],
            ['Asks for', asksFor(p)],
            ['Your questions', p.fields.length ? p.fields.map((f) => f.label).join(', ') : 'None'],
            ['Methods', p.allowed_methods?.length ? p.allowed_methods.map(humanize).join(', ') : 'All'],
            [
              'Discount codes',
              p.allow_coupons ? (
                <>
                  Accepted. <Link to="/subscriptions/coupons">Coupons</Link> that can be used on payment pages work here.
                </>
              ) : (
                'Not accepted'
              ),
            ],
            p.return_url ? ['Return address', p.return_url] : null,
            p.success_message ? ['Thank-you message', p.success_message] : null,
            ['Created', formatDateTime(p.created_at)],
          ]}
        />
      </Section>
      <SplitPlanSection
        id="page-split"
        plan={p.transfers ?? []}
        currency={p.currency}
        canEdit={canManage}
        save={(plan, key) => paymentPages.setTransfers(p.id, plan, key)}
        invalidate={[['payment_pages']]}
        about={`${ownSplits ? 'For the items without a split of their own. ' : ''}Orders are paid at the recipients’ connection, and PayMesh makes these transfers once each payment is captured. The rest stays with you. Customers who already continued to the payment keep the plan they started with.`}
        none={
          ownSplits
            ? 'Only the items above with a split of their own are split. What is paid for the other items stays with you.'
            : 'Orders are not split. Split them to send parts of every order on to recipients, such as sellers or partners. Items can also have a split of their own: edit the page.'
        }
        effect="New orders stay with you, except what items with a split of their own send on. Customers who already continued to the payment are still split."
      />
      <PageOrders page={p} />
      <ConfirmDialog
        open={deactivating}
        onClose={() => setDeactivating(false)}
        title="Deactivate payment page"
        confirmLabel="Deactivate page"
        onConfirm={() => deactivate.mutateAsync()}
        effect={<p>Nobody can start a new payment on this page, including from a printed QR code or a button on a website. You can activate it again later.</p>}
      />
    </>
  );
}

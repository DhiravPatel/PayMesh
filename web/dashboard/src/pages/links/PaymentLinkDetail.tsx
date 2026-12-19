import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { paymentLinks, payments } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Payment } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { CopyButton, DescriptionList, Mono, Money, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { SplitPlanSection } from '../transfers/SplitPlanSection';
import { EditPaymentLink } from './EditPaymentLink';
import { isChoice, presetList, reminderSchedule } from './linkForm';
import { usesOf } from './PaymentLinksList';

const HOUR = 3_600_000;

export default function PaymentLinkDetail() {
  const { id = '' } = useParams();
  const { environment } = useSession();
  const canManage = useCan('payment_links:manage');
  const [dialog, setDialog] = useState<null | 'send' | 'deactivate'>(null);
  const [editing, setEditing] = useState({ key: 0, open: false }); // a new key each time: the form starts from the saved values
  const q = useQuery({ queryKey: ['payment_links', 'detail', id], queryFn: () => paymentLinks.get(id) });
  const paid = useCursorList<Payment>(['payments', 'of_link', id], (c) => payments.list({ ...c, payment_link_id: id }), { enabled: q.isSuccess });
  const send = useApiMutation({
    fn: (_: void, key) => paymentLinks.send(id, key),
    invalidate: [['payment_links']],
    silentError: true,
    successMessage: 'Payment link e-mailed.',
  });
  const deactivate = useApiMutation({
    fn: (_: void, key) => paymentLinks.deactivate(id, key),
    invalidate: [['payment_links']],
    silentError: true,
    successMessage: 'Payment link deactivated.',
  });
  const activate = useApiMutation({
    fn: (_: void, key) => paymentLinks.activate(id, key),
    invalidate: [['payment_links']],
    successMessage: 'Payment link activated.',
  });

  if (q.isPending) return <Loading label="Loading payment link…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const l = q.data;
  const active = l.status === 'active';
  const email = l.customer_notify?.email;
  // The server sends one link at most once an hour.
  const justSent = Boolean(l.emailed_at) && Date.now() - new Date(l.emailed_at!).getTime() < HOUR;
  const choice = isChoice(l);
  const varies = choice || Boolean(l.accept_partial);
  const qr = l.qr_code ? `data:image/svg+xml,${encodeURIComponent(l.qr_code)}` : null;

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/payment-links', label: 'Payment links' }}
        title={
          <>
            {choice ? 'Customer chooses' : formatMoney(l.amount, l.currency)} <StatusBadge status={l.status} />
          </>
        }
        subtitle={<Mono>{l.id}</Mono>}
        actions={
          canManage &&
          l.status !== 'completed' && (
            <>
              <Button onClick={() => setEditing({ key: Date.now(), open: true })}>Edit</Button>
              {active && environment === 'live' && email && (
                <Button onClick={() => setDialog('send')} disabled={justSent} title={justSent ? 'A link can be e-mailed once an hour' : undefined}>
                  {l.emailed_at ? 'Send again by e-mail' : 'Send by e-mail'}
                </Button>
              )}
              {active && (
                <Button variant="danger" onClick={() => setDialog('deactivate')}>
                  Deactivate
                </Button>
              )}
              {l.status === 'inactive' && (
                <Button variant="primary" onClick={() => activate.mutate()} loading={activate.isPending}>
                  Activate
                </Button>
              )}
            </>
          )
        }
      />
      {active && (
        <Section title="Share" id="link-share">
          <div className="secret-box">
            <span className="mono break">{l.url}</span>
            <CopyButton value={l.url} label="Copy link" />
          </div>
          {qr && (
            <p>
              <img src={qr} alt="QR code that opens this payment link" width={200} height={200} className="qr" />
              <br />
              <a href={qr} download={`${l.id}.svg`}>
                Download QR code
              </a>
            </p>
          )}
        </Section>
      )}
      <Section title="Details" id="link-details">
        <DescriptionList
          items={[
            ['Description', l.description || '—'],
            ['Reference', l.reference ? <Mono>{l.reference}</Mono> : '—'],
            choice ? ['Amount', 'Chosen by the customer'] : null,
            choice ? ['Suggested amount', formatMoney(l.amount, l.currency)] : null,
            choice ? ['Minimum', l.min_amount ? formatMoney(l.min_amount, l.currency) : 'None'] : null,
            choice ? ['Maximum', l.max_amount ? formatMoney(l.max_amount, l.currency) : 'None'] : null,
            choice ? ['Preset amounts', presetList(l)] : null,
            l.accept_partial
              ? ['Paid in parts', l.min_partial_amount ? `Yes, at least ${formatMoney(l.min_partial_amount, l.currency)} a part, except the last` : 'Yes, any amount a part']
              : null,
            ['Amount paid', formatMoney(l.amount_paid ?? 0, l.currency)],
            l.accept_partial ? ['Amount due', formatMoney(l.amount_due ?? Math.max(l.amount - (l.amount_paid ?? 0), 0), l.currency)] : null,
            ['Times paid', usesOf(l)],
            ['Expires', l.expires_at ? formatDateTime(l.expires_at) : 'Never'],
            l.allowed_methods && l.allowed_methods.length > 0 ? ['Methods', l.allowed_methods.map(humanize).join(', ')] : null,
            ['Customer e-mail', email ?? '—'],
            email ? ['Last e-mailed', l.emailed_at ? formatDateTime(l.emailed_at) : 'Never'] : null,
            ['Created', formatDateTime(l.created_at)],
          ]}
        />
      </Section>
      {(email || (l.reminder_days?.length ?? 0) > 0 || l.remind_before_expiry || (l.reminders_sent ?? 0) > 0) && (
        <Section title="Reminders" id="link-reminders">
          <DescriptionList
            items={[
              ['Schedule', reminderSchedule(l)],
              ['Next reminder', l.next_reminder_at ? formatDateTime(l.next_reminder_at) : 'None'],
              ['Reminders sent', String(l.reminders_sent ?? 0)],
            ]}
          />
          {environment !== 'live' && <p className="muted small">Reminders go to live links only; this test link is never e-mailed.</p>}
        </Section>
      )}
      {((l.transfers?.length ?? 0) > 0 || l.status !== 'completed') && (
        <SplitPlanSection
          id="link-split"
          plan={l.transfers ?? []}
          currency={l.currency}
          amount={varies ? null : l.amount}
          fixedAmounts={!varies}
          canEdit={canManage && l.status !== 'completed'}
          save={(plan, key) => paymentLinks.setTransfers(id, plan, key)}
          invalidate={[['payment_links']]}
          about="Every payment of this link is captured at the recipients’ connection, and PayMesh makes these transfers once it is captured. The rest stays with you. Customers who already continued to the payment keep the plan they started with."
          none="Payments of this link are not split. Split them to send parts of every payment on to recipients, such as sellers or partners."
          effect="New payments stay with you in full. Customers who already continued to the payment are still split."
        />
      )}
      <Section title="Payments" id="link-payments">
        <QueryState query={paid} isEmpty={paid.items.length === 0} empty={<EmptyState title="No payments yet">Payments made through this link appear here.</EmptyState>}>
          <Table
            caption="Payments made through this link"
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
        open={dialog === 'send'}
        onClose={() => setDialog(null)}
        title="Send payment link"
        tone="primary"
        confirmLabel="Send e-mail"
        onConfirm={() => send.mutateAsync()}
        effect={<p>The link is e-mailed to <strong>{email}</strong>. It can be sent again after an hour.</p>}
      />
      <ConfirmDialog
        open={dialog === 'deactivate'}
        onClose={() => setDialog(null)}
        title="Deactivate payment link"
        confirmLabel="Deactivate link"
        onConfirm={() => deactivate.mutateAsync()}
        effect={<p>Nobody can start a new payment with this link, including from a printed QR code, and no reminders are sent. You can activate it again later.</p>}
      />
      <EditPaymentLink key={editing.key} open={editing.open} onClose={() => setEditing((e) => ({ ...e, open: false }))} link={l} live={environment === 'live'} />
    </>
  );
}

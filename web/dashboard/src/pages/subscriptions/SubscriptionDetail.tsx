import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { subscriptions } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Subscription, SubscriptionCharge } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { Callout, CopyButton, DescriptionList, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';
import { ChangePlan, Lines } from './ChangePlan';

type Action = 'pause' | 'resume' | 'cancel' | 'cancel_later';
type ChargeAction = { charge: SubscriptionCharge; action: 'retry' | 'void' };

const LABELS: Record<Action, string> = { pause: 'Pause subscription', resume: 'Resume subscription', cancel: 'Cancel now', cancel_later: 'Cancel at period end' };
const DONE: Record<Action, string> = {
  pause: 'Subscription paused.',
  resume: 'Subscription resumed.',
  cancel: 'Subscription cancelled.',
  cancel_later: 'The subscription ends on its next billing date.',
};
const EFFECTS: Record<Action, string> = {
  pause: 'Nothing is debited until you resume. Billing dates in between are not billed later.',
  resume: 'Billing continues on the next billing date.',
  cancel: 'No more debits are sent, and approval given for this subscription is revoked. A debit already sent can still go through. This cannot be undone.',
  cancel_later: 'The customer keeps the period they paid for. Nothing more is debited.',
};

const isEnded = (s: Subscription) => s.status === 'cancelled' || s.status === 'completed';

// Shows the customer's approval, and the result of test debits, without a reload. Live debits take a day.
const refresh = (s?: Subscription) => (s && (s.status === 'incomplete' || (!s.livemode && !isEnded(s))) ? 5000 : false);

export default function SubscriptionDetail() {
  const { id = '' } = useParams();
  const [pending, setPending] = useState<Action | null>(null);
  const [pendingCharge, setPendingCharge] = useState<ChargeAction | null>(null);
  const [changing, setChanging] = useState(false);
  const canManage = useCan('mandates:manage');
  const q = useQuery({
    queryKey: ['subscriptions', 'detail', id],
    queryFn: () => subscriptions.get(id),
    refetchInterval: (s) => refresh(s.state.data),
  });
  const charges = useCursorList<SubscriptionCharge>(['subscriptions', 'charges', id], (c) => subscriptions.charges(id, c), { enabled: q.isSuccess, refetchInterval: refresh(q.data) });
  const invalidate = [['subscriptions'], ['payments'], ['mandates']];
  const act = useApiMutation({
    fn: (a: Action, key) => (a === 'cancel_later' ? subscriptions.action(id, 'cancel', { at_period_end: true }, key) : subscriptions.action(id, a, {}, key)),
    invalidate,
    silentError: true,
    successMessage: (_, a) => DONE[a],
  });
  const bill = useApiMutation({ fn: (_: 'bill', key) => subscriptions.action(id, 'bill_now', {}, key), invalidate, successMessage: 'Debit sent.' });
  const keep = useApiMutation({ fn: (_: 'keep', key) => subscriptions.keep(id, key), invalidate, successMessage: 'The subscription continues.' });
  const actCharge = useApiMutation({
    fn: (a: ChargeAction, key) => subscriptions.chargeAction(id, a.charge.id, a.action, key),
    invalidate,
    silentError: true,
    successMessage: (c) => (c.status === 'void' ? 'Charge voided.' : c.status === 'paid' ? 'The customer paid.' : c.status === 'processing' ? 'Debit sent.' : 'The debit failed again.'),
  });

  if (q.isPending) return <Loading label="Loading subscription…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const s = q.data;
  const billing = s.status === 'active' || s.status === 'past_due';
  const ended = isEnded(s);
  const charge = pendingCharge?.charge;

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/subscriptions', label: 'Subscriptions' }}
        title={<>{s.plan_name} <StatusBadge status={s.status} /></>}
        subtitle={<Mono>{s.id}</Mono>}
        actions={
          canManage &&
          !ended && (
            <>
              {!s.livemode && billing && (
                <Button loading={bill.isPending} onClick={() => bill.mutate('bill')}>
                  Bill now (test)
                </Button>
              )}
              <Button onClick={() => setChanging(true)}>Change plan</Button>
              {billing && <Button onClick={() => setPending('pause')}>Pause</Button>}
              {s.status === 'paused' && s.pause_reason !== 'mandate' && <Button onClick={() => setPending('resume')}>Resume</Button>}
              {billing && s.next_billing_at && <Button onClick={() => setPending('cancel_later')}>Cancel at period end</Button>}
              {s.cancel_at_period_end && (
                <Button loading={keep.isPending} onClick={() => keep.mutate('keep')}>
                  Undo cancellation
                </Button>
              )}
              <Button variant="danger" onClick={() => setPending('cancel')}>
                Cancel now
              </Button>
            </>
          )
        }
      />
      {s.status === 'unpaid' && <Callout tone="warning">Every try to debit the customer failed, so billing stopped. Send the customer the payment link, or retry or void the unpaid charge.</Callout>}
      {s.pause_reason === 'mandate' && <Callout tone="warning">The mandate is paused. Billing continues when it is active again.</Callout>}
      {s.cancel_at_period_end && !ended && <Callout tone="warning">This subscription ends on its next billing date.</Callout>}
      {s.checkout_url && (
        <Section title="Approval link" id="subscription-approval">
          <p>Send this link to the customer. Billing starts after they approve. It works for 30 days.</p>
          <div className="secret-box">
            <span className="mono break">{s.checkout_url}</span>
            <CopyButton value={s.checkout_url} label="Copy link" />
          </div>
        </Section>
      )}
      <Section title="Subscription" id="subscription-summary">
        <DescriptionList
          items={[
            ['Customer', <Link key="c" to={`/customers/${s.customer_id}`} className="mono">{s.customer_id}</Link>],
            ['Mandate', <Link key="m" to={`/mandates/${s.mandate_id}`} className="mono">{s.mandate_id}</Link>],
            ['Amount', <Money key="a" amount={s.amount} currency={s.currency} />],
            ['Billed', humanize(s.frequency)],
            ['Periods billed', s.total_cycles ? `${s.cycles} of ${s.total_cycles}` : String(s.cycles)],
            s.current_period_start ? ['Current period', `${formatDateTime(s.current_period_start)} to ${formatDateTime(s.current_period_end)}`] : null,
            ended ? null : ['Next billing', formatDateTime(s.next_billing_at)],
            !ended && s.pending_lines.length > 0 ? ['Next payment', <Money key="n" amount={Math.max(0, s.amount + s.pending_amount)} currency={s.currency} />] : null,
            s.cancelled_at ? ['Cancelled', formatDateTime(s.cancelled_at)] : null,
            s.cancelled_at && s.cancellation_reason ? ['Reason', humanize(s.cancellation_reason)] : null,
            ['Created', formatDateTime(s.created_at)],
          ]}
        />
        {s.manage_url && (
          <p>
            <CopyButton value={s.manage_url} label="Copy customer page link" /> The customer sees their payments there, and can pay or cancel.
          </p>
        )}
        {s.pending_lines.length > 0 && (
          <>
            <h3>{s.pending_amount < 0 ? 'Credit for the next payments' : 'Added to the next payment'}</h3>
            <Lines lines={s.pending_lines} currency={s.currency} caption="Waiting for the next payment" total={['Total', s.pending_amount]} />
          </>
        )}
      </Section>
      <Section title="Charges" id="subscription-charges">
        <QueryState query={charges} isEmpty={charges.items.length === 0} empty={<EmptyState title="Nothing billed yet" />}>
          <Table
            caption="Charges of this subscription"
            captionHidden
            rows={charges.items}
            rowKey={(c) => c.id}
            columns={[
              { header: 'No.', cell: (c) => c.cycle },
              { header: 'Period from', cell: (c) => formatDateTime(c.period_start) },
              { header: 'Amount', align: 'right', cell: (c) => (c.amount === 0 && c.status === 'paid' && !c.payment_id ? 'Paid by credit' : <Money amount={c.amount} currency={c.currency} />) },
              {
                header: 'Details',
                cell: (c) =>
                  c.lines.length > 0 && (
                    <details className="json-details">
                      <summary>
                        {c.lines.length} {c.lines.length === 1 ? 'line' : 'lines'}
                        <span className="sr-only"> of charge {c.cycle}</span>
                      </summary>
                      <Lines lines={c.lines} currency={c.currency} caption={`Charge ${c.cycle}`} total={['Total', c.amount]} />
                    </details>
                  ),
              },
              {
                header: 'Status',
                cell: (c) => (
                  <>
                    <StatusBadge status={c.status} />
                    {c.failure_message && <div className="muted">{c.failure_message}</div>}
                    {c.next_attempt_at && <div className="muted">Next try {formatDateTime(c.next_attempt_at)}</div>}
                    {c.duplicate_payment_id && (
                      <div>
                        Paid twice. Refund <Link to={`/payments/${c.duplicate_payment_id}`}>the second payment</Link>.
                      </div>
                    )}
                  </>
                ),
              },
              { header: 'Tries', align: 'right', cell: (c) => c.attempts, priority: 'low' },
              { header: 'Payment', cell: (c) => (c.payment_id ? <Link to={`/payments/${c.payment_id}`} className="mono">{c.payment_id}</Link> : '—') },
              {
                header: 'Actions',
                cell: (c) =>
                  canManage &&
                  (c.status === 'unpaid' || c.status === 'retrying') && (
                    <>
                      {c.pay_url && <CopyButton value={c.pay_url} label="Copy payment link" />}{' '}
                      {!ended && s.status !== 'paused' && c.failure_code !== 'outcome_uncertain' && (
                        <Button size="sm" onClick={() => setPendingCharge({ charge: c, action: 'retry' })}>
                          Retry
                        </Button>
                      )}{' '}
                      <Button size="sm" onClick={() => setPendingCharge({ charge: c, action: 'void' })}>
                        Void
                      </Button>
                    </>
                  ),
              },
            ]}
          />
          <Pagination page={charges.page} hasPrev={charges.hasPrev} hasNext={charges.hasNext} onPrev={charges.prev} onNext={charges.next} isFetching={charges.isFetching} />
        </QueryState>
      </Section>
      <ChangePlan open={changing} onClose={() => setChanging(false)} sub={s} />
      <ConfirmDialog
        open={pending !== null}
        onClose={() => setPending(null)}
        title={pending ? LABELS[pending] : ''}
        tone={pending === 'resume' ? 'primary' : 'danger'}
        confirmLabel={pending ? LABELS[pending] : 'Confirm'}
        onConfirm={() => act.mutateAsync(pending!)}
        effect={<p>{pending ? EFFECTS[pending] : ''}</p>}
      />
      <ConfirmDialog
        open={pendingCharge !== null}
        onClose={() => setPendingCharge(null)}
        title={pendingCharge?.action === 'void' ? 'Void charge' : 'Retry charge'}
        tone={pendingCharge?.action === 'void' ? 'danger' : 'primary'}
        confirmLabel={pendingCharge?.action === 'void' ? 'Void charge' : 'Debit now'}
        onConfirm={() => actCharge.mutateAsync(pendingCharge!)}
        effect={
          <p>
            {charge && pendingCharge.action === 'retry' && `The customer is debited ${formatMoney(charge.amount, charge.currency)} now.`}
            {charge && pendingCharge.action === 'void' && `${formatMoney(charge.amount, charge.currency)} is not collected. Use this too when the customer paid another way. This cannot be undone.`}
          </p>
        }
      />
    </>
  );
}

import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { coupons, mandates, subscriptions } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Subscription, SubscriptionCharge } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { TextField } from '../../components/Field';
import { Callout, CopyButton, DescriptionList, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { couponDuration, couponOff, couponValue, periodsLeft } from '../../lib/coupons';
import { formatDateTime, humanize } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';
import { SplitPlanSection } from '../transfers/SplitPlanSection';
import { ChangeMandate } from './ChangeMandate';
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
  cancel_later: 'The customer keeps the period they paid for. No new period is debited.',
};

/** Gives the subscription a coupon from its next payment. A mandate for a fixed amount cannot take one. */
function ApplyCoupon({ open, onClose, sub }: { open: boolean; onClose: () => void; sub: Subscription }) {
  const [code, setCode] = useState('');
  const m = useQuery({ queryKey: ['mandates', 'detail', sub.mandate_id], queryFn: () => mandates.get(sub.mandate_id), enabled: open });
  const fixed = m.data?.amount_rule === 'fixed';
  const apply = useApiMutation({
    fn: (c: string, key) => subscriptions.setCoupon(sub.id, c, key),
    invalidate: [['subscriptions'], ['coupons']],
    silentError: true,
    successMessage: 'Coupon applied.',
    onSuccess: () => {
      setCode('');
      onClose();
    },
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (code.trim() && !fixed) apply.mutate(code.trim());
  };
  return (
    <Dialog open={open} onClose={onClose} title="Apply coupon" busy={apply.isPending} error={apply.error}>
      <form onSubmit={submit} className="form">
        {fixed && <Callout tone="warning">Not possible: the mandate debits a fixed amount.</Callout>}
        <TextField label="Coupon" hint="Its code or ID, e.g. WELCOME10." value={code} onChange={(e) => setCode(e.target.value)} maxLength={64} required autoFocus />
        <p className="muted">The discount starts with the next payment. It counts as one use of the coupon.</p>
        <div className="form-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={apply.isPending} disabled={!code.trim() || fixed}>
            Apply coupon
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

const isEnded = (s: Subscription) => s.status === 'cancelled' || s.status === 'completed';

// Shows the customer's approval, and the result of test debits, without a reload. Live debits take a day.
const refresh = (s?: Subscription) => (s && (s.status === 'incomplete' || (!s.livemode && !isEnded(s))) ? 5000 : false);

export default function SubscriptionDetail() {
  const { id = '' } = useParams();
  const [pending, setPending] = useState<Action | null>(null);
  const [pendingCharge, setPendingCharge] = useState<ChargeAction | null>(null);
  const [changing, setChanging] = useState(false);
  const [movingMandate, setMovingMandate] = useState(false);
  const [droppingMove, setDroppingMove] = useState(false);
  const [refundingCredit, setRefundingCredit] = useState(false);
  const [coupon, setCoupon] = useState<'apply' | 'remove' | null>(null);
  const canManage = useCan('mandates:manage');
  const canRefund = useCan('refunds:create');
  const q = useQuery({
    queryKey: ['subscriptions', 'detail', id],
    queryFn: () => subscriptions.get(id),
    refetchInterval: (s) => refresh(s.state.data),
  });
  const couponId = q.data?.coupon_id;
  const cq = useQuery({ queryKey: ['coupons', 'detail', couponId], queryFn: () => coupons.get(couponId!), enabled: Boolean(couponId) });
  // The debits are captured where the mandate is, so a split plan takes recipients of that connection.
  const mandateId = q.data?.mandate_id;
  const mq = useQuery({ queryKey: ['mandates', 'detail', mandateId], queryFn: () => mandates.get(mandateId!), enabled: Boolean(mandateId) && canManage });
  const charges = useCursorList<SubscriptionCharge>(['subscriptions', 'charges', id], (c) => subscriptions.charges(id, c), { enabled: q.isSuccess, refetchInterval: refresh(q.data) });
  const invalidate = [['subscriptions'], ['payments'], ['mandates']];
  const act = useApiMutation({
    fn: (a: Action, key) => (a === 'cancel_later' ? subscriptions.action(id, 'cancel', { at_period_end: true }, key) : subscriptions.action(id, a, {}, key)),
    invalidate,
    silentError: true,
    successMessage: (_, a) => DONE[a],
  });
  const bill = useApiMutation({ fn: (_: 'bill', key) => subscriptions.action(id, 'bill_now', {}, key), invalidate, successMessage: 'Debit sent.' });
  const removeCoupon = useApiMutation({ fn: (_: 'remove', key) => subscriptions.setCoupon(id, null, key), invalidate, successMessage: 'Coupon removed.' });
  const dropMove = useApiMutation({ fn: (_: 'drop', key) => subscriptions.cancelMandateChange(id, key), invalidate, successMessage: 'The subscription stays on its mandate.' });
  const refundCredit = useApiMutation({
    fn: (_: 'refund', key) => subscriptions.refundCredit(id, {}, key),
    invalidate: [...invalidate, ['refunds']],
    successMessage: (r) =>
      r.refundable_credit > 0
        ? `${formatMoney(r.amount, r.currency)} refunded. ${formatMoney(r.refundable_credit, r.currency)} could not be refunded from the subscription's payments.`
        : `${formatMoney(r.amount, r.currency)} refunded.`,
  });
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
  const off = s.coupon_id && cq.data ? couponOff(cq.data, s.amount) : 0;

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
              {s.status !== 'incomplete' && <Button onClick={() => setMovingMandate(true)}>Change mandate</Button>}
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
      {ended && s.refundable_credit > 0 && (
        <Callout tone="info">
          <p>
            The customer had {formatMoney(s.refundable_credit, s.currency)} of credit left when the subscription ended. It can be refunded from the subscription&apos;s
            payments.
          </p>
          {canRefund && <Button onClick={() => setRefundingCredit(true)}>Refund credit</Button>}
        </Callout>
      )}
      {s.cancel_at_period_end && !ended && (
        <Callout tone="warning">
          This subscription ends on its next billing date.{s.pending_amount > 0 && ' What the plan change still owes is debited that day.'}
        </Callout>
      )}
      {s.pending_mandate && !ended && (
        <Section
          title="New mandate waiting for approval"
          id="subscription-pending-mandate"
          actions={canManage && <Button onClick={() => setDroppingMove(true)}>Keep the current mandate</Button>}
        >
          <p>
            The subscription moves to <Link to={`/mandates/${s.pending_mandate.id}`} className="mono">{s.pending_mandate.id}</Link> once the customer approves it, by{' '}
            {formatDateTime(s.pending_mandate.approve_by)}. Until then it debits its current mandate.
          </p>
          {s.pending_mandate.checkout_url && (
            <div className="secret-box">
              <span className="mono break">{s.pending_mandate.checkout_url}</span>
              <CopyButton value={s.pending_mandate.checkout_url} label="Copy link" />
            </div>
          )}
        </Section>
      )}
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
            !ended && (s.pending_lines.length > 0 || off > 0) ? ['Next payment', <Money key="n" amount={Math.max(0, s.amount - off + s.pending_amount)} currency={s.currency} />] : null,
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
      <Section
        title="Coupon"
        id="subscription-coupon"
        actions={
          canManage &&
          !ended &&
          (s.coupon_id ? <Button onClick={() => setCoupon('remove')}>Remove coupon</Button> : <Button onClick={() => setCoupon('apply')}>Apply coupon</Button>)
        }
      >
        {!s.coupon_id ? (
          <p className="muted">No coupon. Payments are the full price of the plan.</p>
        ) : cq.data ? (
          <DescriptionList
            items={[
              ['Coupon', <span key="c">{cq.data.name}{cq.data.code && <> <Mono>{cq.data.code}</Mono></>}</span>],
              ['Discount', `${couponValue(cq.data)} ${couponDuration(cq.data)}`],
              ['Still reduces', periodsLeft(s.coupon_periods_left)],
            ]}
          />
        ) : cq.isError ? (
          <ErrorState error={cq.error} onRetry={() => void cq.refetch()} />
        ) : (
          <Loading label="Loading coupon…" />
        )}
      </Section>
      <SplitPlanSection
        id="subscription-split"
        plan={s.transfers ?? []}
        currency={s.currency}
        canEdit={canManage && !ended}
        amount={s.amount}
        connectionId={mq.data?.connection_id}
        save={(plan, key) => subscriptions.setTransfers(s.id, plan, key)}
        invalidate={[['subscriptions']]}
        about="PayMesh makes these transfers once each payment is captured. The rest stays with you. A payment uses the plan in place when it starts."
        none="Payments are not split. Split them to send parts of every payment on to recipients, such as sellers or partners."
        effect="Payments that start from now on stay with you in full. A payment already started is still split."
      />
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
      <ChangePlan open={changing} onClose={() => setChanging(false)} sub={s} coupon={s.coupon_id ? cq.data : undefined} />
      <ApplyCoupon open={coupon === 'apply'} onClose={() => setCoupon(null)} sub={s} />
      <ChangeMandate open={movingMandate} onClose={() => setMovingMandate(false)} sub={s} />
      <ConfirmDialog
        open={droppingMove}
        onClose={() => setDroppingMove(false)}
        title="Keep the current mandate"
        confirmLabel="Keep the current mandate"
        onConfirm={() => dropMove.mutateAsync('drop')}
        effect={<p>The new mandate is no longer used for this subscription. One PayMesh made for the change is withdrawn, so the customer cannot approve it any more.</p>}
      />
      <ConfirmDialog
        open={refundingCredit}
        onClose={() => setRefundingCredit(false)}
        title="Refund credit"
        tone="primary"
        confirmLabel={`Refund ${formatMoney(s.refundable_credit, s.currency)}`}
        onConfirm={() => refundCredit.mutateAsync('refund')}
        effect={
          <p>
            {formatMoney(s.refundable_credit, s.currency)} is refunded from the subscription&apos;s latest payments to the customer. It counts toward your refund limit.
          </p>
        }
      />
      <ConfirmDialog
        open={coupon === 'remove'}
        onClose={() => setCoupon(null)}
        title="Remove coupon"
        confirmLabel="Remove coupon"
        onConfirm={() => removeCoupon.mutateAsync('remove')}
        effect={<p>The next payments are the full price of the plan. Giving the coupon again counts as another use.</p>}
      />
      <ConfirmDialog
        open={pending !== null}
        onClose={() => setPending(null)}
        title={pending ? LABELS[pending] : ''}
        tone={pending === 'resume' ? 'primary' : 'danger'}
        confirmLabel={pending ? LABELS[pending] : 'Confirm'}
        onConfirm={() => act.mutateAsync(pending!)}
        effect={
          <p>
            {pending ? EFFECTS[pending] : ''}
            {pending === 'cancel_later' && s.pending_amount > 0 && ` Only what the plan change still owes, ${formatMoney(s.pending_amount, s.currency)}, is debited on the last day.`}
          </p>
        }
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

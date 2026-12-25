import { useId, useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { mandates, plans, subscriptions } from '../../api/endpoints';
import type { Coupon, Subscription, SubscriptionLine } from '../../api/types';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { SelectField } from '../../components/Field';
import { Callout, Money } from '../../components/Misc';
import { couponOff } from '../../lib/coupons';
import { formatDate, humanize } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useApiMutation } from '../../lib/useApiMutation';

type Proration = 'next_payment' | 'none';

/** The parts of a payment and their total. A credit is negative. */
export function Lines({ lines, currency, caption, total }: { lines: SubscriptionLine[]; currency: string; caption: string; total: [string, number] }) {
  return (
    <table className="table table--compact">
      <caption className="sr-only">{caption}</caption>
      <thead>
        <tr>
          <th scope="col">For</th>
          <th scope="col" className="align-right">Amount</th>
        </tr>
      </thead>
      <tbody>
        {lines.map((l, i) => (
          <tr key={i}>
            <td>{l.description}</td>
            <td className="align-right">
              <Money amount={l.amount} currency={currency} />
            </td>
          </tr>
        ))}
      </tbody>
      <tfoot>
        <tr>
          <th scope="row">{total[0]}</th>
          <td className="align-right">
            <strong>
              <Money amount={total[1]} currency={currency} />
            </strong>
          </td>
        </tr>
      </tfoot>
    </table>
  );
}

/** Moves a subscription to another plan, now with the price difference, or from the next payment. */
export function ChangePlan({ open, onClose, sub, coupon }: { open: boolean; onClose: () => void; sub: Subscription; coupon?: Coupon }) {
  const name = useId();
  const [planId, setPlanId] = useState('');
  const [proration, setProration] = useState<Proration>('next_payment');
  const q = useQuery({ queryKey: ['plans', 'active'], queryFn: () => plans.list({ active: true, limit: 100 }), enabled: open });
  // Plans of the same frequency first: another frequency starts a new schedule and cannot be prorated.
  const list = (q.data?.data ?? [])
    .filter((p) => p.id !== sub.plan_id && p.currency === sub.currency)
    .sort((a, b) => Number(a.frequency !== sub.frequency) - Number(b.frequency !== sub.frequency));
  const plan = list.find((p) => p.id === planId) ?? list[0];
  const newFrequency = Boolean(plan) && plan!.frequency !== sub.frequency;
  const m = useQuery({ queryKey: ['mandates', 'detail', sub.mandate_id], queryFn: () => mandates.get(sub.mandate_id), enabled: open });
  const fixed = m.data?.amount_rule === 'fixed';
  const choice: Proration = fixed || newFrequency ? 'none' : proration;
  const preview = useQuery({
    queryKey: ['subscriptions', 'preview', sub.id, plan?.id],
    queryFn: () => subscriptions.previewChange(sub.id, plan!.id),
    enabled: open && Boolean(plan) && choice === 'next_payment',
  });
  const change = useApiMutation({
    fn: (body: { plan_id: string; proration: Proration }, key) => subscriptions.changePlan(sub.id, body, key),
    invalidate: [['subscriptions']],
    silentError: true,
    successMessage: 'Plan changed.',
    onSuccess: onClose,
  });

  const p = preview.data;
  const next = choice === 'none' ? (plan ? Math.max(0, plan.amount - (coupon ? couponOff(coupon, plan.amount) : 0) + sub.pending_amount) : undefined) : p?.next_payment_amount;
  const when = sub.next_billing_at ? ` on ${formatDate(sub.next_billing_at)}` : '';
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (plan) change.mutate({ plan_id: plan.id, proration: choice });
  };
  const choices: { value: Proration; label: string; hint: string }[] = [
    {
      value: 'next_payment',
      label: 'Apply the price difference to the next payment (proration)',
      hint: fixed
        ? 'Not possible: the mandate debits a fixed amount.'
        : newFrequency
          ? 'Not possible with another frequency: the new schedule starts on the next billing date.'
          : 'The unused time of this period is credited and the rest is charged at the new price. The mandate allows one debit a period, so this waits for the next payment.',
    },
    { value: 'none', label: 'New price from the next payment', hint: 'The period that is running stays as it is.' },
  ];

  return (
    <Dialog open={open} onClose={onClose} title="Change plan" busy={change.isPending} error={change.error ?? preview.error ?? q.error}>
      {q.isSuccess && list.length === 0 ? (
        <p>
          No other active plan is billed in {sub.currency}. <Link to="/subscriptions/plans">Create a plan</Link>
        </p>
      ) : (
        <form onSubmit={submit} className="form">
          <SelectField
            label="New plan"
            value={plan?.id ?? ''}
            onChange={(e) => setPlanId(e.target.value)}
            options={list.map((x) => ({ value: x.id, label: `${x.name}, ${formatMoney(x.amount, x.currency)} ${humanize(x.frequency).toLowerCase()}` }))}
          />
          <fieldset className="fieldset">
            <legend>When the new price starts</legend>
            {choices.map((c) => (
              <div key={c.value} className="field field--checkbox">
                <input
                  id={`${name}-${c.value}`}
                  type="radio"
                  name={name}
                  value={c.value}
                  checked={choice === c.value}
                  disabled={c.value === 'next_payment' && (fixed || newFrequency)}
                  onChange={() => setProration(c.value)}
                  aria-describedby={`${name}-${c.value}-hint`}
                />
                <label htmlFor={`${name}-${c.value}`}>{c.label}</label>
                <p id={`${name}-${c.value}-hint`} className="field__hint">
                  {c.hint}
                </p>
              </div>
            ))}
          </fieldset>
          <div aria-live="polite">
            {newFrequency && plan && (
              <p>
                The subscription is billed {humanize(plan.frequency).toLowerCase()} from the next billing date{when}. The period that is running keeps its dates. The mandate must
                allow {humanize(plan.frequency).toLowerCase()} payments.
              </p>
            )}
            {choice === 'next_payment' && preview.isPending && plan && <p className="muted">Working out the price difference…</p>}
            {choice === 'next_payment' && p && (p.proration.length === 0 ? (
              <p>No period is running, so there is nothing to prorate.</p>
            ) : (
              <Lines lines={p.proration} currency={p.currency} caption="Price difference" total={['Price difference', p.proration_amount]} />
            ))}
            {next !== undefined && (
              <p>
                Next payment{when}: <strong><Money amount={next} currency={sub.currency} /></strong>
                {next === 0 && ', paid by credit'}
              </p>
            )}
            {plan && next !== undefined && m.data && Math.max(plan.amount, next) > m.data.max_amount && (
              <Callout tone="warning">The mandate allows at most {formatMoney(m.data.max_amount, sub.currency)} a debit, so this change is refused.</Callout>
            )}
          </div>
          <div className="form-actions">
            <Button onClick={onClose}>Cancel</Button>
            <Button type="submit" variant="primary" loading={change.isPending} disabled={!plan || (choice === 'next_payment' && !p)}>
              Change plan
            </Button>
          </div>
        </form>
      )}
    </Dialog>
  );
}

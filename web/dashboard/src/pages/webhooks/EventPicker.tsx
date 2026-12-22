import { useId, useState } from 'react';
import { Button } from '../../components/Button';
import { TextField } from '../../components/Field';

/** Event catalogue (spec 07 §7.2.4). */
export const EVENT_CATALOGUE: Record<string, string[]> = {
  payment: [
    'payment.created', 'payment.requires_review', 'payment.requires_action', 'payment.processing', 'payment.authorized',
    'payment.succeeded', 'payment.failed', 'payment.attempt_failed', 'payment.cancelled', 'payment.expired',
    'payment.capture_failed', 'payment.duplicate_detected',
  ],
  refund: ['refund.created', 'refund.processing', 'refund.succeeded', 'refund.failed', 'refund.reversed'],
  invoice: ['invoice.issued'],
  credit_note: ['credit_note.issued'],
  mandate: ['mandate.requires_action', 'mandate.active', 'mandate.paused', 'mandate.revoked', 'mandate.expired', 'mandate.failed'],
  subscription: [
    'subscription.created', 'subscription.active', 'subscription.past_due', 'subscription.unpaid', 'subscription.paused',
    'subscription.cancelled', 'subscription.completed', 'subscription.updated',
  ],
  subscription_charge: ['subscription_charge.paid', 'subscription_charge.failed', 'subscription_charge.duplicate_payment'],
  dispute: ['dispute.created', 'dispute.updated', 'dispute.closed', 'dispute.evidence_due_soon'],
  checkout_session: ['checkout_session.completed', 'checkout_session.expired'],
  payment_link: ['payment_link.paid', 'payment_link.completed', 'payment_link.expired'],
  payment_page_order: ['payment_page_order.paid'],
  qr_code: ['qr_code.created', 'qr_code.closed'],
  virtual_account: ['virtual_account.created', 'virtual_account.closed'],
  transfer: ['transfer.processed', 'transfer.failed', 'transfer.reversed'],
  transfer_plan: ['transfer_plan.failed'],
  refund_transfer_reversal: ['refund_transfer_reversal.failed'],
  batch: ['batch.completed'],
  payment_method: ['payment_method.attached', 'payment_method.detached'],
  customer: ['customer.updated'],
  connection: ['connection.health_changed', 'connection.credentials_invalid'],
  reconciliation: ['reconciliation.completed', 'reconciliation.discrepancy_detected'],
  settlement: ['settlement.reported'],
};

export const ALL_EVENT_TYPES = Object.values(EVENT_CATALOGUE).flat();

/** Does a subscription pattern (with `*` wildcards) match an event type? */
export function matchesPattern(pattern: string, type: string): boolean {
  if (pattern === '*') return true;
  if (pattern.endsWith('.*')) return type.startsWith(pattern.slice(0, -1));
  return pattern === type;
}

/** Subscription picker with per-group wildcards (`payment.*`) and an "all events" wildcard. */
export function EventPicker({ value, onChange }: { value: string[]; onChange: (v: string[]) => void }) {
  const [custom, setCustom] = useState('');
  const base = useId();
  const all = value.includes('*');
  const toggle = (pattern: string, on: boolean) => {
    let next = value.filter((v) => v !== pattern);
    if (on) {
      if (pattern === '*') next = [];
      else if (pattern.endsWith('.*')) next = next.filter((v) => !matchesPattern(pattern, v));
      next = [...next, pattern];
    }
    onChange(next);
  };
  const customPatterns = value.filter((v) => v !== '*' && !ALL_EVENT_TYPES.includes(v) && !(v.endsWith('.*') && v.slice(0, -2) in EVENT_CATALOGUE));

  return (
    <fieldset className="fieldset">
      <legend>Events to send</legend>
      <div className="field field--checkbox">
        <input id={`${base}-all`} type="checkbox" checked={all} onChange={(e) => toggle('*', e.target.checked)} />
        <label htmlFor={`${base}-all`}>All events (*)</label>
      </div>
      {Object.entries(EVENT_CATALOGUE).map(([group, types]) => {
        const wildcard = `${group}.*`;
        const groupOn = all || value.includes(wildcard);
        return (
          <fieldset key={group} className="fieldset fieldset--nested" disabled={all}>
            <legend>{group}</legend>
            <div className="field field--checkbox">
              <input id={`${base}-${group}`} type="checkbox" checked={groupOn} onChange={(e) => toggle(wildcard, e.target.checked)} />
              <label htmlFor={`${base}-${group}`}>
                All {group} events (<code>{wildcard}</code>)
              </label>
            </div>
            <div className="checkbox-grid">
              {types.map((t) => (
                <div className="field field--checkbox" key={t}>
                  <input
                    id={`${base}-${t}`}
                    type="checkbox"
                    disabled={groupOn}
                    checked={groupOn || value.includes(t)}
                    onChange={(e) => toggle(t, e.target.checked)}
                  />
                  <label htmlFor={`${base}-${t}`}>{t}</label>
                </div>
              ))}
            </div>
          </fieldset>
        );
      })}
      {customPatterns.length > 0 && (
        <p className="small">
          Other patterns:{' '}
          {customPatterns.map((p) => (
            <span key={p}>
              <code>{p}</code>{' '}
              <Button size="sm" variant="ghost" onClick={() => toggle(p, false)} aria-label={`Remove ${p}`}>
                Remove
              </Button>
            </span>
          ))}
        </p>
      )}
      <div className="filters__form--inline">
        <TextField label="Add custom pattern" placeholder="e.g. payment.*" value={custom} onChange={(e) => setCustom(e.target.value)} />
        <Button
          size="sm"
          onClick={() => {
            const v = custom.trim();
            if (v && !value.includes(v)) onChange([...value, v]);
            setCustom('');
          }}
        >
          Add pattern
        </Button>
      </div>
      {value.length === 0 && <p className="field__error">Select at least one event.</p>}
    </fieldset>
  );
}

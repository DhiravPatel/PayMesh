import { useId } from 'react';
import { Link } from 'react-router-dom';
import type { Payment, TransferPlan, TransferPlanItem } from '../../api/types';
import { Badge } from '../../components/Badge';
import type { Tone } from '../../components/Icon';
import { Callout } from '../../components/Misc';
import { Table } from '../../components/Table';
import { humanize } from '../../lib/format';
import { planHoldText, planShareText } from './plan';

const PLAN_TONES: Record<string, Tone> = { pending: 'warning', done: 'success', failed: 'danger', skipped: 'neutral' };

export function PlanStatusBadge({ status }: { status: string }) {
  return <Badge tone={PLAN_TONES[status] ?? 'neutral'}>{humanize(status)}</Badge>;
}

/** The transfers of a split plan, read-only: recipient, share, hold and description. */
export function PlanTable({
  items,
  currency,
  amount,
  recipientName,
  caption = 'Split plan',
}: {
  items: readonly TransferPlanItem[];
  currency: string;
  /** The amount of each payment, when known: a percentage is shown with what it comes to. */
  amount?: number | null;
  recipientName: (id: string) => string;
  caption?: string;
}) {
  return (
    <Table
      caption={caption}
      captionHidden
      rows={items.map((it, i) => ({ ...it, i }))}
      rowKey={(it) => String(it.i)}
      columns={[
        { header: 'Recipient', cell: (it) => <Link to={`/transfers/recipients/${it.recipient_id}`}>{recipientName(it.recipient_id)}</Link> },
        { header: 'Share', align: 'right', cell: (it) => planShareText(it, currency, amount) },
        { header: 'On hold', cell: (it) => planHoldText(it) },
        { header: 'Description', cell: (it) => it.description || '—', priority: 'low' },
      ]}
    />
  );
}

/** The split plan of a payment and what became of it, in the payment's Transfers section. */
export function PaymentPlan({ plan, payment: p, recipientName }: { plan: TransferPlan; payment: Payment; recipientName: (id: string) => string }) {
  const id = useId();
  const captured = p.status === 'succeeded' && p.amount_captured > 0;
  return (
    <section aria-labelledby={id} className="plan-status">
      <h3 id={id} className="subhead">
        Split plan <PlanStatusBadge status={plan.status} />
      </h3>
      {plan.status === 'pending' && (
        <p className="muted small">
          {captured
            ? 'The payment is captured: PayMesh makes these transfers within about a minute.'
            : 'Waits for the capture: PayMesh makes these transfers once the payment is captured.'}
        </p>
      )}
      {plan.status === 'done' &&
        (plan.transfer_ids.length > 0 ? (
          <p className="small">
            Made {plan.transfer_ids.length === 1 ? 'transfer' : 'transfers'}{' '}
            {plan.transfer_ids.map((t, i) => (
              <span key={t}>
                {i > 0 && ', '}
                <Link to={`/transfers/${t}`} className="mono">
                  {t}
                </Link>
              </span>
            ))}
            . Each transfer has its own status below.
          </p>
        ) : (
          <p className="muted small">Done: every share was too small to transfer.</p>
        ))}
      {plan.status === 'failed' && (
        <Callout tone="danger">
          <strong>The split plan could not be carried out: {plan.failure_message || 'no reason was given'}.</strong> PayMesh made none of its
          transfers and does not try again. Transfer by hand if the money should still go to the recipients.
        </Callout>
      )}
      {plan.status === 'skipped' && (
        <p className="muted small">Skipped: {plan.failure_message || 'the payment was not captured'}. Nothing was transferred.</p>
      )}
      <PlanTable items={plan.transfers} currency={p.currency} amount={captured ? p.amount_captured : null} recipientName={recipientName} caption="Planned transfers" />
    </section>
  );
}

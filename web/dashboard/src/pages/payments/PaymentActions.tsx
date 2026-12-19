import { useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { payments } from '../../api/endpoints';
import type { CreateRefundRequest, Payment, Refund } from '../../api/types';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { CheckboxField, SelectField, TextField } from '../../components/Field';
import { Callout } from '../../components/Misc';
import { describeError } from '../../api/errors';
import { humanize } from '../../lib/format';
import { amountHelp, formatMoney, minorToDecimalString, parseMajorToMinor } from '../../lib/money';
import { isUnclear, useApiMutation } from '../../lib/useApiMutation';
import { useCan } from '../../lib/permissions';
import { REFUND_REASONS, useConnections } from '../../lib/queries';
import { hasShareToTakeBack, transfersOfPayment, useCanTransfer } from '../transfers/transfer';

const REASON_OPTIONS = REFUND_REASONS.map((value) => ({ value, label: humanize(value) }));

const CANCEL_REASONS = [
  { value: 'requested_by_customer', label: 'Requested by customer' },
  { value: 'duplicate', label: 'Duplicate' },
  { value: 'fraudulent', label: 'Fraudulent' },
  { value: 'abandoned', label: 'Abandoned' },
];

export function refundableAmount(p: Payment): number {
  return Math.max(0, p.amount_captured - p.amount_refunded - p.amount_refund_pending);
}

/** One charge a refund can return: the payment itself, or a duplicate charge by its provider id. */
export interface Charge {
  id: string;
  refundable: number;
}

/** Duplicate charges of a payment the customer paid twice, with what is left to refund on each. */
export function duplicateCharges(p: Payment): Charge[] {
  return (p.attempts ?? [])
    .filter((a) => a.status === 'succeeded')
    .flatMap((a) => [...(a.duplicate_capture && a.provider_payment_id ? [a.provider_payment_id] : []), ...(a.duplicate_provider_payment_ids ?? [])])
    .map((id) => {
      const refunded = (p.refunds ?? [])
        .filter((r) => r.provider_payment_id === id && r.status !== 'failed' && r.status !== 'cancelled')
        .reduce((sum, r) => sum + r.amount, 0);
      return { id, refundable: Math.max(0, p.amount - refunded) };
    });
}

const CANCELLABLE = new Set(['created', 'requires_review', 'requires_customer_action', 'authorized']);
const TERMINAL = new Set(['succeeded', 'failed', 'cancelled', 'expired']);

/** Action bar for a payment: refund, capture, cancel, sync, review. */
export function PaymentActions({ payment }: { payment: Payment }) {
  const [open, setOpen] = useState<null | 'refund' | 'capture' | 'cancel' | 'approve' | 'reject'>(null);
  const canRefund = useCan('refunds:create');
  const canManage = useCan('payments:manage');
  const invalidate = [['payments'], ['refunds']];
  const refundable = refundableAmount(payment) + duplicateCharges(payment).reduce((sum, c) => sum + c.refundable, 0);
  const fmt = (v: number) => formatMoney(v, payment.currency);

  const sync = useApiMutation({
    fn: (_: void, key) => payments.sync(payment.id, key),
    invalidate,
    successMessage: 'Status inquiry sent to the provider. The payment has been refreshed.',
  });
  const capture = useApiMutation({
    fn: (amount: number | undefined, key) => payments.capture(payment.id, amount, key),
    invalidate,
    silentError: true,
    successMessage: 'Capture requested.',
  });
  const cancel = useApiMutation({
    fn: (reason: string, key) => payments.cancel(payment.id, reason, key),
    invalidate,
    silentError: true,
    successMessage: 'Payment cancelled.',
  });
  const review = useApiMutation({
    fn: (decision: 'approve' | 'reject', key) => payments.review(payment.id, decision, key),
    invalidate,
    silentError: true,
    successMessage: (_r, d) => (d === 'approve' ? 'Payment approved and released for routing.' : 'Payment rejected.'),
  });

  const [cancelReason, setCancelReason] = useState('requested_by_customer');
  const [captureInput, setCaptureInput] = useState(minorToDecimalString(payment.amount_capturable, payment.currency));
  useEffect(() => {
    if (open === 'capture') setCaptureInput(minorToDecimalString(payment.amount_capturable, payment.currency));
  }, [open, payment.amount_capturable, payment.currency]);
  const captureMinor = parseMajorToMinor(captureInput, payment.currency);
  const captureValid = captureMinor !== null && captureMinor > 0 && captureMinor <= payment.amount_capturable;

  return (
    <div className="action-bar" role="group" aria-label="Payment actions">
      {payment.status === 'succeeded' && (
        <Button
          variant="primary"
          onClick={() => setOpen('refund')}
          disabled={!canRefund || refundable <= 0}
          title={!canRefund ? 'Your role cannot create refunds in this environment' : refundable <= 0 ? 'Nothing left to refund' : undefined}
        >
          Refund
        </Button>
      )}
      {canManage && payment.status === 'authorized' && (
        <Button variant="primary" onClick={() => setOpen('capture')}>
          Capture
        </Button>
      )}
      {canManage && payment.status === 'requires_review' && (
        <>
          <Button variant="primary" onClick={() => setOpen('approve')}>
            Approve
          </Button>
          <Button variant="danger" onClick={() => setOpen('reject')}>
            Reject
          </Button>
        </>
      )}
      {canManage && CANCELLABLE.has(payment.status) && (
        <Button variant="danger" onClick={() => setOpen('cancel')}>
          Cancel payment
        </Button>
      )}
      {(!TERMINAL.has(payment.status) || payment.outcome_uncertain) && (
        <Button onClick={() => sync.mutate()} loading={sync.isPending}>
          Sync with provider
        </Button>
      )}

      <RefundDialog open={open === 'refund'} onClose={() => setOpen(null)} payment={payment} />

      <ConfirmDialog
        open={open === 'capture'}
        onClose={() => setOpen(null)}
        title="Capture payment"
        tone="primary"
        confirmLabel={captureValid ? `Capture ${fmt(captureMinor!)}` : 'Capture'}
        confirmDisabled={!captureValid}
        onConfirm={() => capture.mutateAsync(captureMinor === payment.amount_capturable ? undefined : captureMinor!)}
        effect={
          <p>
            Captures funds held by the authorization of <strong>{fmt(payment.amount)}</strong>. Up to{' '}
            <strong>{fmt(payment.amount_capturable)}</strong> can be captured. Partial capture only works when the provider
            supports it; any uncaptured remainder is released by the provider.
          </p>
        }
      >
        <TextField
          label={`Amount to capture (${payment.currency})`}
          inputMode="decimal"
          value={captureInput}
          onChange={(e) => setCaptureInput(e.target.value)}
          error={captureValid ? null : `Enter an amount between ${fmt(1)} and ${fmt(payment.amount_capturable)}`}
        />
      </ConfirmDialog>

      <ConfirmDialog
        open={open === 'cancel'}
        onClose={() => setOpen(null)}
        title="Cancel payment"
        confirmLabel="Cancel payment"
        onConfirm={() => cancel.mutateAsync(cancelReason)}
        effect={
          <p>
            {payment.status === 'authorized' ? (
              <>
                The authorization of <strong>{fmt(payment.amount)}</strong> will be <strong>voided</strong> and the held funds
                released to the customer.
              </>
            ) : (
              <>
                Payment <strong>{payment.id}</strong> for <strong>{fmt(payment.amount)}</strong> will be marked{' '}
                <strong>cancelled</strong>; the provider order is cancelled where supported. If the provider later reports a
                success, PayMesh records it as a late success and alerts you.
              </>
            )}{' '}
            This cannot be undone.
          </p>
        }
      >
        <SelectField label="Reason" value={cancelReason} onChange={(e) => setCancelReason(e.target.value)} options={CANCEL_REASONS} />
      </ConfirmDialog>

      <ConfirmDialog
        open={open === 'approve'}
        onClose={() => setOpen(null)}
        title="Approve payment"
        tone="primary"
        confirmLabel="Approve and route"
        onConfirm={() => review.mutateAsync('approve')}
        effect={
          <p>
            The risk review is cleared and PayMesh routes <strong>{fmt(payment.amount)}</strong> to a provider. The customer may
            be charged.
          </p>
        }
      />
      <ConfirmDialog
        open={open === 'reject'}
        onClose={() => setOpen(null)}
        title="Reject payment"
        confirmLabel="Reject payment"
        onConfirm={() => review.mutateAsync('reject')}
        effect={
          <p>
            The payment of <strong>{fmt(payment.amount)}</strong> is marked <strong>failed</strong> without contacting a
            provider. No money moves. This cannot be undone.
          </p>
        }
      />
    </div>
  );
}

/** Two-step refund: enter amount/reason, then confirm the exact effect. */
export function RefundDialog({ open, onClose, payment }: { open: boolean; onClose: () => void; payment: Payment }) {
  const duplicates = duplicateCharges(payment);
  const [charge, setCharge] = useState('');
  const refundable = charge ? (duplicates.find((c) => c.id === charge)?.refundable ?? 0) : refundableAmount(payment);
  const conns = useConnections();
  const [step, setStep] = useState<'form' | 'confirm'>('form');
  const [amountInput, setAmountInput] = useState(minorToDecimalString(refundable, payment.currency));
  const [reason, setReason] = useState('requested_by_customer');
  const [speed, setSpeed] = useState<'normal' | 'instant'>('normal');
  const [takeBack, setTakeBack] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Taking the transfers back needs payments:write too, and a transfer with something left to give back.
  const canTransfer = useCanTransfer();
  const xfrs = useQuery({ ...transfersOfPayment(payment.id), enabled: open && canTransfer && payment.amount_captured > 0 });
  const offerTakeBack = canTransfer && !charge && (xfrs.data ?? []).some(hasShareToTakeBack);
  const reverseTransfers = offerTakeBack && takeBack;
  // A refund without an answer may exist. The form keeps it: sent again unchanged, it has the same
  // Idempotency-Key and is made only once.
  const [unclear, setUnclear] = useState(false);
  useEffect(() => {
    if (open && !unclear) {
      setAmountInput(minorToDecimalString(refundable, payment.currency));
      setStep('form');
      setError(null);
    }
  }, [open, unclear, refundable, payment.currency]);
  const amount = parseMajorToMinor(amountInput, payment.currency);
  const amountError =
    amount === null
      ? amountHelp(payment.currency)
      : amount <= 0
        ? 'Amount must be greater than zero'
        : amount > refundable
          ? `At most ${formatMoney(refundable, payment.currency)} can be refunded`
          : null;

  const refund = useApiMutation({
    fn: (body: CreateRefundRequest, key) => payments.refund(payment.id, body, key),
    invalidate: [['payments'], ['refunds']],
    silentError: true,
    successMessage: (r: Refund) => `Refund ${r.id} created (${r.status}).`,
  });

  const close = (done = !unclear) => {
    if (done) {
      setUnclear(false);
      setStep('form');
      setCharge('');
      setReason('requested_by_customer');
      setTakeBack(false);
      setError(null);
    }
    onClose();
  };

  const submit = async () => {
    setError(null);
    try {
      await refund.mutateAsync({
        amount: amount!,
        reason: reason as CreateRefundRequest['reason'],
        speed,
        ...(charge ? { provider_payment_id: charge } : {}),
        ...(reverseTransfers ? { reverse_transfers: true } : {}),
      });
      close(true);
    } catch (e) {
      if (isUnclear(e)) setUnclear(true);
      setError(describeError(e));
    }
  };

  const fmt = (v: number) => formatMoney(v, payment.currency);
  return (
    <Dialog
      open={open}
      onClose={() => close()}
      title={step === 'form' ? 'Refund payment' : 'Confirm refund'}
      busy={refund.isPending}
      footer={
        step === 'form' ? (
          <>
            <Button onClick={() => close()}>Cancel</Button>
            <Button variant="primary" disabled={Boolean(amountError)} onClick={() => setStep('confirm')}>
              Review refund
            </Button>
          </>
        ) : (
          <>
            <Button onClick={() => setStep('form')} disabled={refund.isPending}>
              Back
            </Button>
            <Button variant="danger" onClick={submit} loading={refund.isPending}>
              Refund {amount !== null ? fmt(amount) : ''}
            </Button>
          </>
        )
      }
    >
      {unclear && (
        <Callout tone="warning">
          The last refund got no answer, so it may have been made. Check the payment’s Refunds tab. “Refund” without changes is safe: it is made only
          once. With another amount or reason it is a second refund.
        </Callout>
      )}
      {step === 'form' ? (
        <div className="form">
          {duplicates.length > 0 && (
            <SelectField
              label="Charge to refund"
              value={charge}
              onChange={(e) => {
                setCharge(e.target.value);
                setReason(e.target.value ? 'duplicate' : 'requested_by_customer');
              }}
              options={[
                { value: '', label: 'The payment' },
                ...duplicates.map((c) => ({ value: c.id, label: `Duplicate charge ${c.id} (${fmt(c.refundable)} refundable)` })),
              ]}
            />
          )}
          <p>
            Captured {fmt(payment.amount_captured)} · refunded {fmt(payment.amount_refunded)} · pending{' '}
            {fmt(payment.amount_refund_pending)} · <strong>refundable {fmt(refundable)}</strong>
          </p>
          <TextField
            label={`Refund amount (${payment.currency})`}
            inputMode="decimal"
            value={amountInput}
            onChange={(e) => setAmountInput(e.target.value)}
            error={amountInput ? amountError : 'Amount is required'}
            required
          />
          <SelectField label="Reason" value={reason} onChange={(e) => setReason(e.target.value)} options={REASON_OPTIONS} />
          <SelectField
            label="Speed"
            value={speed}
            onChange={(e) => setSpeed(e.target.value as 'normal' | 'instant')}
            options={[
              { value: 'normal', label: 'Normal' },
              { value: 'instant', label: 'Instant (only if the provider supports it; may incur a fee)' },
            ]}
          />
          {offerTakeBack && (
            <CheckboxField
              label="Take the sellers’ shares back"
              hint="Each recipient gives back their share of this refund once it succeeds."
              checked={takeBack}
              onChange={(e) => setTakeBack(e.target.checked)}
            />
          )}
        </div>
      ) : (
        <div className="confirm__effect">
          <p>
            <strong>{fmt(amount!)}</strong> will be refunded to the customer for {charge ? `duplicate charge ${charge} of ` : ''}payment{' '}
            <strong>{payment.id}</strong> (order{' '}
            {payment.order_id}) through <strong>{payment.connection_id ? conns.name(payment.connection_id) : payment.provider}</strong>
            {speed === 'instant' ? ' as an instant refund' : ''}.
          </p>
          {reverseTransfers && (
            <p>
              Once the refund succeeds, each recipient gives back their share of it.
            </p>
          )}
          {!unclear && (
            <p>
              After this refund, <strong>{fmt(refundable - (amount ?? 0))}</strong> remains refundable.{' '}
              {amount === refundable ? 'This is a full refund of the remaining amount.' : 'This is a partial refund.'}
            </p>
          )}
          <Callout tone="warning">Refunds are sent to the provider and cannot be reversed from PayMesh.</Callout>
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
        </div>
      )}
    </Dialog>
  );
}

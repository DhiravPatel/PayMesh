import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { transfers } from '../../api/endpoints';
import { describeError, isApiError } from '../../api/errors';
import { fetchAllPages } from '../../api/pagination';
import type { Payment, Transfer, TransferInput, TransferPlan } from '../../api/types';
import { Button } from '../../components/Button';
import { CheckboxField, SelectField, TextField } from '../../components/Field';
import { Callout, Money, Section } from '../../components/Misc';
import { EmptyState, QueryState } from '../../components/States';
import { sentence } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useLeaveWarning } from '../../lib/leave';
import { useApiMutation } from '../../lib/useApiMutation';
import { PaymentPlan } from './PlanViews';
import { MAX_DESCRIPTION, MAX_ROWS, emptyRow, leftToTransfer, readRows, rowFieldOf, transferable, useCanManageRecipients, useCanTransfer, useRecipients } from './transfer';
import type { RowDraft, RowErrors } from './transfer';
import { TransfersTable } from './TransfersTable';

/** The split plan of a payment, or null when it has none (404). Read while it waits for the capture. */
function usePaymentPlan(p: Payment) {
  const captured = p.status === 'succeeded' && p.amount_captured > 0;
  return useQuery({
    queryKey: ['transfer_plans', p.id],
    queryFn: async (): Promise<TransferPlan | null> => {
      try {
        return await transfers.plan(p.id);
      } catch (e) {
        if (isApiError(e) && e.status === 404) return null;
        throw e;
      }
    },
    // A captured payment's plan is carried out within about a minute.
    refetchInterval: (query) => (captured && query.state.data?.status === 'pending' ? 15_000 : false),
  });
}

/**
 * The transfers of a payment: its split plan, if it was made with one, and once it is captured the
 * transfers made and the form that splits it among recipients.
 */
export function PaymentTransfers({ payment: p }: { payment: Payment }) {
  const canTransfer = useCanTransfer();
  const [open, setOpen] = useState(false);
  const captured = p.status === 'succeeded' && p.amount_captured > 0;
  const plan = usePaymentPlan(p);
  const recipients = useRecipients(captured || Boolean(plan.data));
  const list = useQuery({
    queryKey: ['transfers', 'of_payment', p.id],
    queryFn: () => fetchAllPages<Transfer>((c) => transfers.list({ ...c, payment_id: p.id })),
    refetchInterval: (query) => (query.state.data?.some((t) => t.status === 'creating') ? 10_000 : false),
    enabled: captured,
  });
  // The transfers a plan made show up once it is done.
  const queryClient = useQueryClient();
  const planStatus = plan.data?.status;
  const lastStatus = useRef(planStatus);
  useEffect(() => {
    if (lastStatus.current === 'pending' && planStatus && planStatus !== 'pending') void queryClient.invalidateQueries({ queryKey: ['transfers'] });
    lastStatus.current = planStatus;
  }, [planStatus, queryClient]);

  if (!captured && !plan.data) return null;
  const items = list.data ?? [];
  const left = leftToTransfer(p, items);
  const allowed = canTransfer && transferable(p);
  const refunded = p.amount_refunded > 0 || p.amount_refund_pending > 0;

  return (
    <Section
      title="Transfers"
      id="pay-transfers"
      actions={
        allowed &&
        list.isSuccess &&
        left > 0 &&
        !open && (
          <Button variant="primary" onClick={() => setOpen(true)}>
            Transfer
          </Button>
        )
      }
    >
      {plan.data && <PaymentPlan plan={plan.data} payment={p} recipientName={recipients.name} />}
      {plan.isError && (
        <p className="form-error" role="alert">
          The split plan of this payment could not be loaded: {describeError(plan.error)}{' '}
          <Button variant="ghost" size="sm" onClick={() => void plan.refetch()}>
            Retry
          </Button>
        </p>
      )}
      {captured && (
        <>
          {plan.data && <h3 className="subhead">Transfers made</h3>}
          {list.isSuccess && (
            <p className="muted small" role="status">
              <Money amount={left} currency={p.currency} /> of the captured <Money amount={p.amount_captured} currency={p.currency} /> is left to transfer.
              {refunded && ' This payment has refunds, so it cannot be transferred: providers refuse it once a refund has started.'}
            </p>
          )}
          {open && allowed && <TransferForm payment={p} left={left} onDone={() => setOpen(false)} />}
          <QueryState
            query={list}
            isEmpty={items.length === 0}
            empty={
              <EmptyState title="No transfers">
                Send parts of this payment on to sellers or partners: their recipient accounts at the provider. The rest stays with you.
              </EmptyState>
            }
          >
            <TransfersTable rows={items} recipientName={recipients.name} hide="payment" caption="Transfers of this payment" />
          </QueryState>
        </>
      )}
    </Section>
  );
}

function TransferForm({ payment: p, left, onDone }: { payment: Payment; left: number; onDone: () => void }) {
  const canManage = useCanManageRecipients();
  const recipients = useRecipients();
  const form = useRef<HTMLFormElement>(null);
  const [rows, setRows] = useState<RowDraft[]>(() => [emptyRow()]);
  const [tried, setTried] = useState(0);
  useLeaveWarning(rows.some((r) => r.recipient || r.amount || r.description));
  // Only active recipients of the connection that captured the payment can receive it.
  const choices = recipients.list.filter((r) => r.status === 'active' && r.connection_id === p.connection_id);

  const create = useApiMutation({
    fn: (body: TransferInput[], key) => transfers.create(p.id, { transfers: body }, key),
    invalidate: [['transfers']],
    silentError: true,
    successMessage: (res) => {
      const n = res.data.length;
      const failed = res.data.filter((t) => t.status === 'failed').length;
      const waiting = res.data.filter((t) => t.status === 'creating').length;
      const made = `${n === 1 ? 'Transfer' : `${n} transfers`} sent.`;
      if (failed) return `${made} The provider refused ${failed === n ? (n === 1 ? 'it' : 'them') : failed}: see the list.`;
      if (waiting) return `${made} The provider has not confirmed ${waiting === n ? (n === 1 ? 'it' : 'them') : waiting} yet; PayMesh never sends them twice.`;
      return made;
    },
    onSuccess: onDone,
  });

  const { body, errors: local, total, overLeft } = readRows(rows, p.currency, left);
  const refused = isApiError(create.error) ? rowFieldOf(create.error.param) : null;
  const errors: RowErrors[] = rows.map((_, i) =>
    tried === 0 ? {} : { ...(refused && refused.row === i ? { [refused.field]: sentence(create.error!.message) } : {}), ...local[i] },
  );
  const problems = errors.reduce((s, e) => s + Object.keys(e).length, 0);

  const change = (i: number, c: Partial<RowDraft>) => {
    setRows((rs) => rs.map((r, j) => (j === i ? { ...r, ...c, ...(c.onHold === false ? { holdUntil: '' } : {}) } : r)));
    if (create.isError) create.reset();
  };
  const remove = (i: number) => {
    setRows((rs) => rs.filter((_, j) => j !== i));
    if (create.isError) create.reset();
  };

  const serverError = create.error;
  useEffect(() => {
    if (tried > 0) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [tried]);
  useEffect(() => {
    if (serverError) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [serverError]);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (create.isPending) return;
    setTried(tried + 1);
    if (local.some((x) => Object.keys(x).length > 0) || overLeft) return;
    create.mutate(body);
  };

  if (recipients.isPending) return <p className="muted small">Loading recipients…</p>;
  if (choices.length === 0) {
    return (
      <Callout>
        No active recipient belongs to the connection that captured this payment.{' '}
        {canManage ? <Link to="/transfers/recipients/new">Add a recipient</Link> : 'Ask an administrator to add one'}, then transfer.{' '}
        <Button variant="ghost" size="sm" onClick={onDone}>
          Close
        </Button>
      </Callout>
    );
  }

  return (
    <form ref={form} className="transfer-form" onSubmit={submit} noValidate aria-label="Transfer this payment">
      {rows.map((r, i) => {
        const e = errors[i]!;
        return (
          <fieldset key={r.key} className="transfer-row fieldset">
            <legend>Transfer {i + 1}</legend>
            <SelectField
              label="Recipient"
              value={r.recipient}
              onChange={(ev) => change(i, { recipient: ev.target.value })}
              placeholder="Choose a recipient"
              options={choices.map((c) => ({ value: c.id, label: c.reference ? `${c.name} (${c.reference})` : c.name }))}
              error={e.recipient_id}
              required
            />
            <TextField
              label="Amount"
              inputMode="decimal"
              value={r.amount}
              onChange={(ev) => change(i, { amount: ev.target.value })}
              error={e.amount}
              required
            />
            <TextField
              label="Description (optional)"
              value={r.description}
              onChange={(ev) => change(i, { description: ev.target.value })}
              error={e.description}
              maxLength={MAX_DESCRIPTION}
            />
            <div className="transfer-row__hold">
              <CheckboxField label="On hold" checked={r.onHold} onChange={(ev) => change(i, { onHold: ev.target.checked })} error={e.on_hold} />
              <TextField
                label="Hold until (optional)"
                type="datetime-local"
                hint={r.onHold ? 'Empty: until you release it.' : undefined}
                value={r.holdUntil}
                onChange={(ev) => change(i, { holdUntil: ev.target.value })}
                error={e.hold_until}
                disabled={!r.onHold}
              />
            </div>
            {rows.length > 1 && (
              <Button variant="ghost" size="sm" className="transfer-row__remove" onClick={() => remove(i)} aria-label={`Remove transfer ${i + 1}`}>
                Remove
              </Button>
            )}
          </fieldset>
        );
      })}
      <div className="transfer-form__summary">
        <Button size="sm" onClick={() => setRows((rs) => [...rs, emptyRow()])} disabled={rows.length >= MAX_ROWS}>
          Add another transfer
        </Button>
        <p className="small" aria-live="polite">
          These transfers: <strong>{formatMoney(total, p.currency)}</strong> of the {formatMoney(left, p.currency)} left
          {overLeft ? '' : `; ${formatMoney(left - total, p.currency)} stays with you`}.
          {rows.length >= MAX_ROWS && ` At most ${MAX_ROWS} at once.`}
        </p>
      </div>
      {tried > 0 && overLeft && (
        <p className="form-error" role="alert">
          The transfers come to {formatMoney(total, p.currency)}, but only {formatMoney(left, p.currency)} is left to transfer.
        </p>
      )}
      {create.isError && !refused && (
        <p className="form-error" role="alert">
          {describeError(create.error)}
          {isApiError(create.error) && create.error.requestId ? ` (request ${create.error.requestId})` : ''}
        </p>
      )}
      {problems > 0 && (
        <p className="form-error" role="alert">
          Nothing was transferred. {problems === 1 ? 'One field has a problem' : `${problems} fields have a problem`}, marked above.
        </p>
      )}
      <div className="form-actions">
        <Button onClick={onDone} disabled={create.isPending}>
          Cancel
        </Button>
        <Button type="submit" variant="primary" loading={create.isPending}>
          {total > 0 && !overLeft ? `Transfer ${formatMoney(total, p.currency)}` : 'Transfer'}
        </Button>
      </div>
    </form>
  );
}

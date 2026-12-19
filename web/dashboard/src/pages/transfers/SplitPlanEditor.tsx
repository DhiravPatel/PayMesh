import { Link } from 'react-router-dom';
import { isApiError } from '../../api/errors';
import { Button } from '../../components/Button';
import { CheckboxField, SelectField, TextField } from '../../components/Field';
import { Callout } from '../../components/Misc';
import { sentence } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useConnections } from '../../lib/queries';
import { MAX_HOLD_DAYS, MAX_PLAN_ROWS, emptyPlanRow, percentText, planErrorOf, readPlan } from './plan';
import type { PlanCheck, PlanOptions, PlanRowDraft, PlanRowErrors } from './plan';
import { MAX_DESCRIPTION, useCanManageRecipients, useRecipients } from './transfer';

/**
 * The recipients and the plan check of a split plan editor: the form that holds the rows checks them
 * with this before it sends them, and gives the check to the editor.
 */
export function useSplitPlan(rows: readonly PlanRowDraft[], o: Omit<PlanOptions, 'connectionOf' | 'connectionName'>, enabled = true) {
  const recipients = useRecipients(enabled);
  const conns = useConnections(enabled);
  return readPlan(rows, { ...o, connectionOf: (id) => recipients.get(id)?.connection_id, connectionName: (id) => conns.name(id) });
}

/**
 * A split plan: up to ten transfers to active recipients of one connection, each a fixed amount or a
 * percentage of the captured amount, that PayMesh makes once a payment is captured. Shows what the
 * transfers add up to and, when the amount is known, what stays with the merchant. A refusal of the
 * server (param transfers[i].field) is shown on its row.
 */
export function SplitPlanEditor({
  rows,
  onChange,
  check,
  currency,
  percentOnly = false,
  showMissing,
  error,
  errorPrefix = '',
  connectionId,
}: {
  rows: PlanRowDraft[];
  onChange: (rows: PlanRowDraft[]) => void;
  check: PlanCheck;
  currency: string;
  /** Hides fixed amounts: for payments whose amount varies. */
  percentOnly?: boolean;
  /** Marks the fields still empty; before the first submit only what was typed wrong is marked. */
  showMissing: boolean;
  /** The refusal of the server, if any. */
  error?: unknown;
  /** What its param starts with when the plan belongs to a part of the request, such as "items[0].". */
  errorPrefix?: string;
  /** Offers only the recipients of this connection. */
  connectionId?: string;
}) {
  const canManage = useCanManageRecipients();
  const recipients = useRecipients();
  const conns = useConnections();
  const active = recipients.list.filter((r) => r.status === 'active' && (!connectionId || r.connection_id === connectionId));
  const manyConnections = new Set(active.map((r) => r.connection_id)).size > 1;
  const choices = active.map((r) => ({
    value: r.id,
    label: `${r.name}${r.reference ? ` (${r.reference})` : ''}${manyConnections ? ` · ${conns.name(r.connection_id)}` : ''}`,
  }));

  // A saved plan may name a recipient that was disabled since: it is shown, and has to be replaced.
  for (const id of new Set(rows.map((r) => r.recipient))) {
    if (id && !choices.some((c) => c.value === id)) {
      const r = recipients.get(id);
      choices.push({ value: id, label: `${r?.name ?? id} (${r && r.status !== 'active' ? 'disabled' : 'not available'})` });
    }
  }

  const refused = isApiError(error) && error.param?.startsWith(errorPrefix) ? planErrorOf(error.param.slice(errorPrefix.length)) : null;
  const refusedText = refused && isApiError(error) ? sentence(error.message) : null;

  const change = (i: number, c: Partial<PlanRowDraft>) =>
    onChange(rows.map((r, j) => (j === i ? { ...r, ...c, ...(c.onHold === false ? { holdDays: '' } : {}) } : r)));
  const remove = (i: number) => onChange(rows.filter((_, j) => j !== i));

  if (recipients.isPending) return <p className="muted small">Loading recipients…</p>;
  if (choices.length === 0) {
    return (
      <Callout>
        No active recipient to split payments with{connectionId ? ' at the connection these payments are captured at' : ''}.{' '}
        {canManage ? <Link to="/transfers/recipients/new">Add a recipient</Link> : 'Ask an administrator to add one'}, then come back.
      </Callout>
    );
  }

  const summary = [check.fixed > 0 ? formatMoney(check.fixed, currency) : null, check.bps > 0 ? `${percentText(check.bps)} of each payment` : null]
    .filter(Boolean)
    .join(' and ');

  return (
    <div className="transfer-form" role="group" aria-label="Split plan">
      <p className="field__hint">
        {percentOnly
          ? 'The amount of these payments varies, so each transfer is a percentage of what is captured.'
          : 'Each transfer is a fixed amount or a percentage of what is captured.'}{' '}
        Payments are then captured at the recipients’ connection, and PayMesh makes the transfers once each payment is captured.
      </p>
      {rows.map((r, i) => {
        const local = check.errors[i] ?? {};
        const server: PlanRowErrors =
          refused && refused.row === i && refusedText
            ? { [refused.field ?? (percentOnly || r.by === 'percent' ? 'percent' : 'amount')]: refusedText }
            : {};
        const e: PlanRowErrors = { ...server, ...local };
        const byPercent = percentOnly || r.by === 'percent';
        // Before the first submit, an empty field is not marked yet.
        const shown = (field: keyof PlanRowErrors, empty: boolean) => (showMissing || !empty || server[field] ? e[field] : undefined);
        // Required fields are aria-required, not required: the editor checks them itself, and the browser must not stop the form it is in.
        return (
          <fieldset key={r.key} className="transfer-row plan-row fieldset">
            <legend>Transfer {i + 1}</legend>
            <SelectField
              label="Recipient"
              value={r.recipient}
              onChange={(ev) => change(i, { recipient: ev.target.value })}
              placeholder="Choose a recipient"
              options={choices}
              error={shown('recipient_id', !r.recipient)}
              aria-required
            />
            <div className="plan-row__share">
              {!percentOnly && (
                <SelectField
                  label="Split by"
                  value={r.by}
                  onChange={(ev) => change(i, { by: ev.target.value === 'amount' ? 'amount' : 'percent' })}
                  options={[
                    { value: 'percent', label: 'Percent' },
                    { value: 'amount', label: 'Fixed amount' },
                  ]}
                />
              )}
              {byPercent ? (
                <TextField
                  label="Percent"
                  inputMode="decimal"
                  hint="Above 0, at most 100, up to 2 decimals"
                  value={r.percent}
                  onChange={(ev) => change(i, { percent: ev.target.value })}
                  error={shown('percent', !r.percent.trim())}
                  aria-required
                />
              ) : (
                <TextField
                  label="Amount"
                  inputMode="decimal"
                  hint={currency}
                  value={r.amount}
                  onChange={(ev) => change(i, { amount: ev.target.value })}
                  error={shown('amount', !r.amount.trim())}
                  aria-required
                />
              )}
            </div>
            <TextField
              label="Description (optional)"
              hint="Copied to the transfer."
              value={r.description}
              onChange={(ev) => change(i, { description: ev.target.value })}
              error={e.description}
              maxLength={MAX_DESCRIPTION}
            />
            <div className="transfer-row__hold">
              <CheckboxField label="On hold" checked={r.onHold} onChange={(ev) => change(i, { onHold: ev.target.checked })} error={e.on_hold} />
              <TextField
                label="Release after days (optional)"
                inputMode="numeric"
                hint={r.onHold ? `0 to ${MAX_HOLD_DAYS}. Empty or 0: until you release it.` : 'Only for a transfer on hold.'}
                value={r.holdDays}
                onChange={(ev) => change(i, { holdDays: ev.target.value })}
                error={e.hold_days}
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
        <Button size="sm" onClick={() => onChange([...rows, emptyPlanRow()])} disabled={rows.length >= MAX_PLAN_ROWS}>
          Add another transfer
        </Button>
        <p className="small" aria-live="polite">
          {summary ? (
            <>
              These transfers: <strong>{summary}</strong>.
            </>
          ) : (
            'No share entered yet.'
          )}{' '}
          {check.toRecipients !== null && check.kept !== null && !check.problem
            ? `Of ${formatMoney(check.toRecipients + check.kept, currency)}: ${formatMoney(check.toRecipients, currency)} to the recipients, ${formatMoney(check.kept, currency)} stays with you.`
            : !check.problem && 'The rest of each payment stays with you.'}
          {rows.length >= MAX_PLAN_ROWS && ` At most ${MAX_PLAN_ROWS} transfers.`}
        </p>
      </div>
      {check.problem && (
        <p className="form-error" role="alert">
          {check.problem}
        </p>
      )}
      {refused && refused.row === null && refusedText && !check.problem && (
        <p className="form-error" role="alert">
          {refusedText}
        </p>
      )}
    </div>
  );
}

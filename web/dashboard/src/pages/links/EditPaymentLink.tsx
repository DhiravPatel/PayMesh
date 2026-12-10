import { useState } from 'react';
import type { FormEvent } from 'react';
import { paymentLinks } from '../../api/endpoints';
import type { PaymentLinkUpdate } from '../../api/endpoints';
import type { PaymentLink } from '../../api/types';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { CheckboxField, TextField } from '../../components/Field';
import { isoToLocalInput, localInputToIso } from '../../lib/format';
import { amountHelp, formatMoney, minorToDecimalString, parseMajorToMinor } from '../../lib/money';
import { useApiMutation } from '../../lib/useApiMutation';
import { ChoiceFields, LINK_REFERENCE, REFERENCE_HELP, ReminderFields, checkChoice, choiceDraftOf, isChoice, parseReminderDays } from './linkForm';

const sameList = (a: number[] = [], b: number[] = []) => a.length === b.length && a.every((d, i) => d === b[i]);

/**
 * Changes a payment link that is not completed. Only the fields that changed are sent; an emptied
 * field is sent as null, which removes it. The amount, currency and methods never change.
 */
export function EditPaymentLink({ open, onClose, link: l, live }: { open: boolean; onClose: () => void; link: PaymentLink; live: boolean }) {
  // The parent gives it a new key each time it opens, so it starts from the saved values.
  const savedEmail = l.customer_notify?.email;
  const [f, setF] = useState(() => ({
    description: l.description ?? '',
    reference: l.reference ?? '',
    expires: isoToLocalInput(l.expires_at),
    maxUses: l.max_uses ? String(l.max_uses) : '',
    minPartial: l.min_partial_amount ? minorToDecimalString(l.min_partial_amount, l.currency) : '',
    email: '',
    reminderDays: (l.reminder_days ?? []).join(', '),
  }));
  const [removeEmail, setRemoveEmail] = useState(false);
  const [before, setBefore] = useState(Boolean(l.remind_before_expiry));
  const choice = isChoice(l);
  const [choiceDraft, setChoiceDraft] = useState(() => choiceDraftOf(l));
  const set = (key: keyof typeof f) => (e: { target: { value: string } }) => setF({ ...f, [key]: e.target.value });

  const save = useApiMutation({
    fn: (body: PaymentLinkUpdate, key) => paymentLinks.update(l.id, body, key),
    invalidate: [['payment_links']],
    silentError: true,
    successMessage: 'Payment link saved.',
    onSuccess: onClose,
  });

  const newEmail = f.email.trim();
  const hasEmail = Boolean(newEmail || (savedEmail && !removeEmail));
  const expiresChanged = f.expires !== isoToLocalInput(l.expires_at);
  const expires = localInputToIso(f.expires);
  const uses = f.maxUses.trim();
  const minPartial = f.minPartial.trim() ? parseMajorToMinor(f.minPartial, l.currency) : null;
  const days = hasEmail ? parseReminderDays(f.reminderDays) : undefined;
  const remindBefore = before && hasEmail && Boolean(expires);
  const errors = {
    reference: f.reference.trim() && !LINK_REFERENCE.test(f.reference.trim()) ? REFERENCE_HELP : null,
    expires: expiresChanged && expires && new Date(expires).getTime() <= Date.now() + 60_000 ? 'Choose a time at least a minute from now' : null,
    maxUses:
      uses && (!/^[1-9]\d{0,8}$/.test(uses) || Number(uses) <= l.use_count)
        ? `Enter a whole number more than the ${l.use_count} ${l.use_count === 1 ? 'payment' : 'payments'} so far, or leave it empty for no limit`
        : null,
    minPartial: f.minPartial.trim() ? (!minPartial ? amountHelp(l.currency) : minPartial > l.amount ? 'At most the amount of the link' : null) : null,
    days: typeof days === 'string' ? days : null,
  };
  const bounds = checkChoice(choiceDraft, l.currency, l.amount);
  const invalid = Object.values(errors).some(Boolean) || (choice && Object.values(bounds.errors).some(Boolean));

  const body = (): PaymentLinkUpdate => {
    const b: PaymentLinkUpdate = {};
    const description = f.description.trim();
    if (description !== (l.description ?? '')) b.description = description;
    const reference = f.reference.trim();
    if (reference !== (l.reference ?? '')) b.reference = reference || null;
    if (expiresChanged) b.expires_at = expires ?? null;
    if (!l.accept_partial) {
      const maxUses = uses ? Number(uses) : null;
      if (maxUses !== (l.max_uses ?? null)) b.max_uses = maxUses;
    } else if ((minPartial ?? null) !== (l.min_partial_amount ?? null)) {
      b.min_partial_amount = minPartial;
    }
    if (newEmail) b.customer_notify = { email: newEmail };
    else if (removeEmail && savedEmail) b.customer_notify = null;
    const newDays = Array.isArray(days) ? days : [];
    if (!sameList(newDays, l.reminder_days)) b.reminder_days = newDays.length ? newDays : null;
    if (remindBefore !== Boolean(l.remind_before_expiry)) b.remind_before_expiry = remindBefore;
    if (choice) {
      if (bounds.min !== (l.min_amount ?? null)) b.min_amount = bounds.min;
      if (bounds.max !== (l.max_amount ?? null)) b.max_amount = bounds.max;
      if (!sameList(bounds.presets, l.presets)) b.presets = bounds.presets.length ? bounds.presets : null;
    }
    return b;
  };

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (invalid) return;
    const b = body();
    if (Object.keys(b).length) save.mutate(b);
    else onClose();
  };

  return (
    <Dialog open={open} onClose={onClose} title="Edit payment link" busy={save.isPending} error={save.error}>
      <form className="form" onSubmit={submit} noValidate aria-label="Edit payment link">
        <p className="muted small">
          The amount, currency and payment methods cannot change, because customers may already have the link. Clear a field to remove it.
        </p>
        <TextField label="Description" hint="The customer sees this on the payment page." value={f.description} onChange={set('description')} maxLength={255} />
        <TextField label="Reference" value={f.reference} onChange={set('reference')} error={errors.reference} maxLength={64} spellCheck={false} autoComplete="off" />
        <TextField
          label="Expires"
          type="datetime-local"
          hint={l.status === 'expired' ? 'A later time, or none, lets the link take payments again.' : 'Empty: the link does not expire.'}
          value={f.expires}
          onChange={set('expires')}
          error={errors.expires}
        />
        {choice && (
          <>
            <p className="muted small">
              The customer chooses the amount. The suggested amount, {formatMoney(l.amount, l.currency)}, must lie within the minimum and maximum.
            </p>
            <ChoiceFields draft={choiceDraft} onChange={setChoiceDraft} check={bounds} currency={l.currency} />
          </>
        )}
        {l.accept_partial ? (
          <TextField
            label="Smallest part"
            hint={`${minPartial ? `${formatMoney(minPartial, l.currency)}. ` : ''}Each payment but the last must be at least this much. Empty: any amount.`}
            inputMode="decimal"
            value={f.minPartial}
            onChange={set('minPartial')}
            error={errors.minPartial}
          />
        ) : (
          <TextField label="Number of payments" inputMode="numeric" hint="The link closes after this many. Empty: no limit." value={f.maxUses} onChange={set('maxUses')} error={errors.maxUses} />
        )}
        <TextField
          label={savedEmail ? 'New customer e-mail' : 'Customer e-mail'}
          type="email"
          hint={
            savedEmail
              ? `Saved: ${savedEmail}. Empty keeps it. A new address is not e-mailed until you send the link.`
              : 'The link is not e-mailed to it until you send the link.'
          }
          value={f.email}
          onChange={set('email')}
          disabled={removeEmail}
          autoComplete="off"
        />
        {savedEmail && (
          <CheckboxField
            label="Remove the customer e-mail"
            hint="Reminders stop too."
            checked={removeEmail}
            onChange={(e) => {
              setRemoveEmail(e.target.checked);
              if (e.target.checked) setF({ ...f, email: '' });
            }}
          />
        )}
        <ReminderFields
          days={f.reminderDays}
          onDays={(v) => setF({ ...f, reminderDays: v })}
          daysError={errors.days}
          before={before}
          onBefore={setBefore}
          hasEmail={hasEmail}
          hasExpiry={Boolean(expires)}
          live={live}
        />
        <div className="form-actions">
          <Button onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={save.isPending} disabled={invalid}>
            Save changes
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

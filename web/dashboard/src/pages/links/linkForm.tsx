import type { PaymentLink } from '../../api/types';
import { CheckboxField, TextField } from '../../components/Field';
import { formatMoney } from '../../lib/money';

/** A link's reference: 1 to 64 printable characters without spaces. */
export const LINK_REFERENCE = /^[!-~]{1,64}$/;
export const REFERENCE_HELP = 'Up to 64 letters, digits or symbols, without spaces';

const MAX_REMINDERS = 3;
const MAX_REMINDER_DAY = 60;

/**
 * Parses the reminder days typed as "3, 7, 14": undefined when empty, an error message when they
 * are not up to three different whole days from 1 to 60, else the days in order.
 */
export function parseReminderDays(value: string): number[] | undefined | string {
  const parts = value.split(/[\s,]+/).filter(Boolean);
  if (parts.length === 0) return undefined;
  if (parts.length > MAX_REMINDERS) return `At most ${MAX_REMINDERS} days`;
  const days: number[] = [];
  for (const p of parts) {
    const d = /^\d{1,2}$/.test(p) ? Number(p) : NaN;
    if (!(d >= 1 && d <= MAX_REMINDER_DAY)) return `Enter days from 1 to ${MAX_REMINDER_DAY}, e.g. 3, 7`;
    if (days.includes(d)) return `Day ${d} is listed twice`;
    days.push(d);
  }
  return days.sort((a, b) => a - b);
}

/** "Days 3 and 7 after it was created, and a day before it expires". */
export function reminderSchedule(l: Pick<PaymentLink, 'reminder_days' | 'remind_before_expiry'>): string {
  const days = l.reminder_days ?? [];
  const parts: string[] = [];
  if (days.length > 0) {
    const list = days.length === 1 ? String(days[0]) : `${days.slice(0, -1).join(', ')} and ${days[days.length - 1]}`;
    parts.push(`${days.length === 1 ? 'Day' : 'Days'} ${list} after it was created`);
  }
  if (l.remind_before_expiry) parts.push(parts.length ? 'a day before it expires' : 'A day before it expires');
  return parts.length ? parts.join(', and ') : 'None';
}

/** What is paid and left of a link paid in parts, e.g. "₹200.00 paid, ₹299.00 due". */
export function partialProgress(l: PaymentLink): string {
  return `${formatMoney(l.amount_paid ?? 0, l.currency)} paid, ${formatMoney(l.amount_due ?? Math.max(l.amount - (l.amount_paid ?? 0), 0), l.currency)} due`;
}

/** The reminder fields of the create and edit forms. Reminders are e-mailed, so they need an address. */
export function ReminderFields({
  days,
  onDays,
  daysError,
  before,
  onBefore,
  hasEmail,
  hasExpiry,
  live,
}: {
  days: string;
  onDays: (v: string) => void;
  daysError?: string | null;
  before: boolean;
  onBefore: (v: boolean) => void;
  hasEmail: boolean;
  hasExpiry: boolean;
  live: boolean;
}) {
  return (
    <fieldset className="fieldset">
      <legend>Reminders</legend>
      <p className="field__hint">
        {hasEmail
          ? 'While the link is unpaid, it is e-mailed to the customer again on these days.'
          : 'Enter a customer e-mail to send reminders.'}{' '}
        Reminders go to live links only{live ? '' : '; test links are never e-mailed'}.
      </p>
      <TextField
        label="Days after creation (optional)"
        hint="Up to 3 days from 1 to 60, e.g. 3, 7, 14"
        inputMode="numeric"
        value={days}
        onChange={(e) => onDays(e.target.value)}
        error={hasEmail ? daysError : null}
        disabled={!hasEmail}
      />
      <CheckboxField
        label="A day before it expires"
        hint={hasExpiry ? undefined : 'Needs an expiry time.'}
        checked={before && hasEmail && hasExpiry}
        onChange={(e) => onBefore(e.target.checked)}
        disabled={!hasEmail || !hasExpiry}
      />
    </fieldset>
  );
}

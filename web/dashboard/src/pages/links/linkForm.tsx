import type { PaymentLink } from '../../api/types';
import { CheckboxField, TextField } from '../../components/Field';
import { amountHelp, formatMoney, minorToDecimalString, parseMajorToMinor } from '../../lib/money';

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

// ---------------- links whose customer chooses the amount ----------------

export const MAX_PRESETS = 4;

export const isChoice = (l: Pick<PaymentLink, 'amount_type'>) => l.amount_type === 'customer_choice';

/** What the bounds and preset amounts fields of a customer_choice link hold, as typed. */
export interface ChoiceDraft {
  min: string;
  max: string;
  /** Always MAX_PRESETS entries; empty ones are left out. */
  presets: string[];
}

export const emptyChoice = (): ChoiceDraft => ({ min: '', max: '', presets: Array<string>(MAX_PRESETS).fill('') });

/** The saved bounds and presets of a link, as the edit form shows them. */
export function choiceDraftOf(l: PaymentLink): ChoiceDraft {
  const d = (v: number | undefined) => (v ? minorToDecimalString(v, l.currency) : '');
  const presets = (l.presets ?? []).slice(0, MAX_PRESETS).map((v) => d(v));
  return { min: d(l.min_amount), max: d(l.max_amount), presets: [...presets, ...Array<string>(MAX_PRESETS - presets.length).fill('')] };
}

export interface ChoiceCheck {
  min: number | null;
  max: number | null;
  /** Smallest first. */
  presets: number[];
  errors: { min: string | null; max: string | null; presets: string | null };
}

/**
 * Checks the bounds and presets of a customer_choice link as the server does: each is a valid
 * amount, the minimum is at most the maximum, and the suggested amount and every preset lie
 * within them, with no preset twice.
 */
export function checkChoice(d: ChoiceDraft, currency: string, suggested: number | null): ChoiceCheck {
  const parse = (v: string) => (v.trim() ? parseMajorToMinor(v.trim(), currency) : null);
  const min = parse(d.min);
  const max = parse(d.max);
  const errors: ChoiceCheck['errors'] = { min: null, max: null, presets: null };
  if (d.min.trim() && !min) errors.min = amountHelp(currency);
  else if (min && suggested && min > suggested) errors.min = `At most the suggested amount, ${formatMoney(suggested, currency)}`;
  if (d.max.trim() && !max) errors.max = amountHelp(currency);
  else if (max && min && max < min) errors.max = 'At least the minimum';
  else if (max && suggested && max < suggested) errors.max = `At least the suggested amount, ${formatMoney(suggested, currency)}`;
  const presets: number[] = [];
  for (const v of d.presets) {
    if (!v.trim()) continue;
    const p = parse(v);
    if (!p) {
      errors.presets = amountHelp(currency);
      break;
    }
    if ((min && p < min) || (max && p > max)) {
      errors.presets = 'Each preset must lie within the minimum and maximum';
      break;
    }
    if (presets.includes(p)) {
      errors.presets = `${formatMoney(p, currency)} is listed twice`;
      break;
    }
    presets.push(p);
  }
  return { min, max, presets: presets.sort((a, b) => a - b), errors };
}

/** The bounds of a customer_choice link: "₹100.00 to ₹5,000.00", "From ₹100.00", "Up to ₹5,000.00" or null. */
export function choiceRange(l: Pick<PaymentLink, 'min_amount' | 'max_amount' | 'currency'>): string | null {
  const min = l.min_amount ? formatMoney(l.min_amount, l.currency) : null;
  const max = l.max_amount ? formatMoney(l.max_amount, l.currency) : null;
  if (min && max) return `${min} to ${max}`;
  if (min) return `From ${min}`;
  if (max) return `Up to ${max}`;
  return null;
}

/** "₹250.00, ₹500.00 and ₹1,000.00", or "None". */
export function presetList(l: Pick<PaymentLink, 'presets' | 'currency'>): string {
  const p = (l.presets ?? []).map((v) => formatMoney(v, l.currency));
  if (p.length === 0) return 'None';
  return p.length === 1 ? p[0]! : `${p.slice(0, -1).join(', ')} and ${p[p.length - 1]}`;
}

/** The bounds and preset amounts of a customer_choice link, in the create and edit forms. */
export function ChoiceFields({
  draft,
  onChange,
  check,
  currency,
  optional,
}: {
  draft: ChoiceDraft;
  onChange: (d: ChoiceDraft) => void;
  check: ChoiceCheck;
  currency: string;
  /** Marks the fields "(optional)", as the create form does. */
  optional?: boolean;
}) {
  const opt = optional ? ' (optional)' : '';
  const hint = (v: number | null, rest: string) => `${v ? `${formatMoney(v, currency)}. ` : ''}${rest}`;
  return (
    <fieldset className="fieldset">
      <legend>Amounts the customer can choose</legend>
      <div className="grid-2">
        <TextField
          label={`Minimum${opt}`}
          hint={hint(check.min, 'Empty: any amount.')}
          inputMode="decimal"
          value={draft.min}
          onChange={(e) => onChange({ ...draft, min: e.target.value })}
          error={check.errors.min}
        />
        <TextField
          label={`Maximum${opt}`}
          hint={hint(check.max, 'Empty: no upper limit.')}
          inputMode="decimal"
          value={draft.max}
          onChange={(e) => onChange({ ...draft, max: e.target.value })}
          error={check.errors.max}
        />
      </div>
      <fieldset className="fieldset fieldset--plain" aria-describedby="link-presets-hint">
        <legend>Preset amounts{opt}</legend>
        <p id="link-presets-hint" className="field__hint">
          Up to {MAX_PRESETS} amounts offered as buttons on the payment page, smallest first. The customer can still type another amount.
        </p>
        <div className="preset-grid">
          {draft.presets.map((v, i) => (
            <TextField
              key={i}
              label={`Preset amount ${i + 1}`}
              hideLabel
              inputMode="decimal"
              placeholder={`Amount ${i + 1}`}
              value={v}
              onChange={(e) => onChange({ ...draft, presets: draft.presets.map((p, j) => (j === i ? e.target.value : p)) })}
            />
          ))}
        </div>
        {check.errors.presets && (
          <p className="field__error" role="alert">
            {check.errors.presets}
          </p>
        )}
      </fieldset>
    </fieldset>
  );
}

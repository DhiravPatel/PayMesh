import type { AnalyticsInterval } from '../../api/types';

/** The ranges the analytics page offers; "custom" uses the From and To fields. */
export type RangeKey = '7d' | '30d' | '90d' | '12m' | 'custom';

export const RANGES: { value: RangeKey; label: string; days: number }[] = [
  { value: '7d', label: '7 days', days: 7 },
  { value: '30d', label: '30 days', days: 30 },
  { value: '90d', label: '90 days', days: 90 },
  { value: '12m', label: '12 months', days: 365 },
  { value: 'custom', label: 'Custom', days: 0 },
];

/** The longest range business analytics cover (internal/analytics MaxBusinessRange). */
export const MAX_RANGE_DAYS = 366;

const DAY = 86_400_000;

/** A day (YYYY-MM-DD) moved by n days. */
export function addDays(day: string, n: number): string {
  return new Date(Date.parse(`${day}T00:00:00Z`) + n * DAY).toISOString().slice(0, 10);
}

/** Days from `from` to `to`, both included (0 when either is not a day or to is before from). */
export function spanDays(from: string, to: string): number {
  const a = Date.parse(`${from}T00:00:00Z`);
  const b = Date.parse(`${to}T00:00:00Z`);
  if (Number.isNaN(a) || Number.isNaN(b) || b < a) return 0;
  return Math.round((b - a) / DAY) + 1;
}

/** The first and last day of a preset ending today (both included). */
export function presetDays(key: Exclude<RangeKey, 'custom'>, today: string): { from: string; to: string } {
  const days = RANGES.find((r) => r.value === key)!.days;
  return { from: addDays(today, -(days - 1)), to: today };
}

/** Daily up to a month, weekly up to about four months, monthly beyond. */
export function autoInterval(days: number): AnalyticsInterval {
  if (days <= 31) return 'day';
  if (days <= 120) return 'week';
  return 'month';
}

/** Why a custom range cannot be shown, or null when it can. */
export function rangeError(from: string, to: string): string | null {
  if (!from || !to) return 'Choose both days.';
  const n = spanDays(from, to);
  if (n === 0) return 'The last day must not be before the first.';
  if (n > MAX_RANGE_DAYS) return `Choose at most ${MAX_RANGE_DAYS} days.`;
  return null;
}

/** "the previous 30 days": what a range is compared with. */
export function previousLabel(days: number): string {
  return days === 1 ? 'the day before' : `the previous ${days} days`;
}

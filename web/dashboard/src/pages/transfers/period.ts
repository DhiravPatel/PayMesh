import { rangeError } from '../analytics/range';

export type PeriodKey = 'this_month' | 'last_month' | 'custom';
export const PERIODS: { value: PeriodKey; label: string }[] = [
  { value: 'this_month', label: 'This month' },
  { value: 'last_month', label: 'Last month' },
  { value: 'custom', label: 'Custom' },
];

const DAY = /^\d{4}-\d{2}-\d{2}$/;

/** The first and last day (both included) of this or the last calendar month; today is YYYY-MM-DD. */
export function monthDays(key: 'this_month' | 'last_month', today: string): { from: string; to: string } {
  const [y, m] = [Number(today.slice(0, 4)), Number(today.slice(5, 7)) - 1 - (key === 'last_month' ? 1 : 0)];
  const day = (t: number) => new Date(t).toISOString().slice(0, 10);
  return { from: day(Date.UTC(y, m, 1)), to: day(Date.UTC(y, m + 1, 0)) };
}

/** The period in an address (?from=&to=, days), so a statement can be linked to. */
export function periodFrom(params: URLSearchParams, today: string): { key: PeriodKey; from: string; to: string } {
  const [from, to] = [params.get('from') ?? '', params.get('to') ?? ''];
  if (!DAY.test(from) && !DAY.test(to)) return { key: 'this_month', ...monthDays('this_month', today) };
  for (const key of ['this_month', 'last_month'] as const) {
    const m = monthDays(key, today);
    if (m.from === from && m.to === to) return { key, ...m };
  }
  return { key: 'custom', from, to };
}

export const periodError = (from: string, to: string) => rangeError(from, to);

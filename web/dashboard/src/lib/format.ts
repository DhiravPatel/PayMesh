/** Display helpers (dates, percentages, labels). Money lives in money.ts. */

export function formatDateTime(ts?: string | null): string {
  if (!ts) return '—';
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return ts;
  return d.toLocaleString(undefined, {
    year: 'numeric',
    month: 'short',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  });
}

/** HH:MM:SS.mmm in UTC — matches the timeline format of spec 14.2. */
export function formatTimeMs(ts: string): string {
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return ts;
  const p = (n: number, w = 2) => String(n).padStart(w, '0');
  return `${p(d.getUTCHours())}:${p(d.getUTCMinutes())}:${p(d.getUTCSeconds())}.${p(d.getUTCMilliseconds(), 3)}`;
}

export function formatDate(ts?: string | null): string {
  if (!ts) return '—';
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return ts;
  return d.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: '2-digit' });
}

/** Ratio 0..1 → "97.3%". */
export function formatPercent(ratio: number | null | undefined, digits = 1): string {
  if (ratio === null || ratio === undefined || Number.isNaN(ratio)) return '—';
  return `${(ratio * 100).toFixed(digits)}%`;
}

/** Success rate with 95% Wilson interval: "97.3% (96.1–98.2%)". */
export function formatRateWithCi(rate: number, ci: [number, number] | undefined, digits = 1): string {
  if (!ci) return formatPercent(rate, digits);
  return `${(rate * 100).toFixed(digits)}% (${(ci[0] * 100).toFixed(digits)}–${(ci[1] * 100).toFixed(digits)}%)`;
}

export function formatMs(ms: number | null | undefined): string {
  if (ms === null || ms === undefined) return '—';
  if (ms >= 10_000) return `${(ms / 1000).toFixed(1)} s`;
  return `${Math.round(ms)} ms`;
}

export function formatCount(n: number | null | undefined): string {
  if (n === null || n === undefined) return '—';
  return new Intl.NumberFormat().format(n);
}

const ACRONYMS = new Set(['upi', 'emi', 'bnpl', 'qr', 'api', 'vpa']);

/** "requires_customer_action" → "Requires customer action"; "upi" → "UPI". */
export function humanize(value?: string | null): string {
  if (!value) return '—';
  const s = value
    .replace(/[_.]+/g, ' ')
    .trim()
    .split(' ')
    .map((w) => (ACRONYMS.has(w) ? w.toUpperCase() : w))
    .join(' ');
  return s.charAt(0).toUpperCase() + s.slice(1);
}

/** "the address is taken" → "The address is taken": the API's messages start in lower case. */
export function sentence(s: string): string {
  return s.charAt(0).toUpperCase() + s.slice(1);
}

/** Whole days from now until `ts` (negative when past). */
export function daysUntil(ts: string, now: Date = new Date()): number {
  const ms = new Date(ts).getTime() - now.getTime();
  return Math.floor(ms / 86_400_000);
}

/** Converts a datetime-local input value to RFC 3339 UTC. */
export function localInputToIso(value: string): string | undefined {
  if (!value) return undefined;
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString();
}

/** Converts an RFC 3339 time to a datetime-local input value (local time, to the minute). */
export function isoToLocalInput(ts?: string | null): string {
  if (!ts) return '';
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return '';
  const p = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

/** The day (YYYY-MM-DD) of a time in a time zone. */
export function dayIn(tz: string, at: Date): string {
  return new Intl.DateTimeFormat('en-CA', { timeZone: tz, year: 'numeric', month: '2-digit', day: '2-digit' }).format(at);
}

/** When a date input's day (YYYY-MM-DD) starts in a time zone; `plusDays` 1 is when it ends. */
export function dayStart(value: string, tz: string, plusDays = 0): string | undefined {
  const wall = Date.parse(`${value}T00:00:00Z`) + plusDays * 86_400_000;
  if (Number.isNaN(wall)) return undefined;
  const clock = new Intl.DateTimeFormat('sv-SE', { timeZone: tz, dateStyle: 'short', timeStyle: 'medium' });
  const ahead = (t: number) => Date.parse(`${clock.format(t).replace(' ', 'T')}Z`) - t;
  // Twice: the first guess can be on the other side of a clock change.
  return new Date(wall - ahead(wall - ahead(wall))).toISOString();
}

/** "Dec 05, 2026 – Dec 07, 2026" for [from, to), or one date for one day. */
export function formatPeriod(from: string, to: string, tz: string): string {
  const day = (t: number) => new Date(t).toLocaleDateString(undefined, { timeZone: tz, year: 'numeric', month: 'short', day: '2-digit' });
  const [a, b] = [day(Date.parse(from)), day(Math.max(Date.parse(from), Date.parse(to) - 1))];
  return a === b ? a : `${a} – ${b}`;
}

export function isoDaysAgo(days: number, now: Date = new Date()): string {
  return new Date(now.getTime() - days * 86_400_000).toISOString();
}

/** The date in a time zone, as YYYY-MM-DD. */
export function isoDate(d: Date, tz: string): string {
  return new Intl.DateTimeFormat('en-CA', { timeZone: tz, year: 'numeric', month: '2-digit', day: '2-digit' }).format(d);
}

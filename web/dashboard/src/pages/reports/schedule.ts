import type { Environment, ReportFrequency, ReportKind, ReportSchedule, ReportScheduleCreateRequest, ReportScheduleUpdateRequest, Role, DataExport } from '../../api/types';
import { humanize } from '../../lib/format';
import { can } from '../../lib/permissions';

/** The kinds of report, with what each e-mails. */
export const KINDS = [
  { value: 'summary', label: 'Summary', hint: 'Sales, refunds, disputes, customers, payment methods and failures, in the e-mail.' },
  { value: 'export', label: 'Export', hint: 'A file of the records you choose. The e-mail links to this dashboard, where it is downloaded after signing in.' },
] as const;

export const FREQUENCIES = [
  { value: 'daily', label: 'Every day', covers: 'Each report covers the day before.' },
  { value: 'weekly', label: 'Every week', covers: 'Each report covers the week before, Monday to Sunday.' },
  { value: 'monthly', label: 'Every month', covers: 'Each report covers the month before.' },
] as const;

/** 1 is Monday, 7 Sunday, as the API counts them. */
export const WEEKDAYS = ['', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday', 'Sunday'] as const;

export const EXPORT_OBJECTS = [
  { value: 'payments', label: 'Payments' },
  { value: 'refunds', label: 'Refunds' },
  { value: 'attempts', label: 'Payment attempts' },
  { value: 'events', label: 'Events' },
  { value: 'disputes', label: 'Disputes' },
  { value: 'customers', label: 'Customers' },
  { value: 'reconciliation_items', label: 'Reconciliation items' },
  { value: 'invoices', label: 'Invoices and credit notes' },
  { value: 'transfers', label: 'Transfers' },
  { value: 'transfer_entries', label: 'Recipient statements' },
] as const;

export const FORMATS = [
  { value: 'csv', label: 'CSV' },
  { value: 'jsonl', label: 'JSON Lines' },
] as const;

export const SCHEDULE_STATUSES = ['active', 'paused'] as const;
export const RUN_STATUSES = ['pending', 'sent', 'failed'] as const;
export const MAX_RECIPIENTS = 20;
export const MAX_NAME = 100;

const MONTHS = ['January', 'February', 'March', 'April', 'May', 'June', 'July', 'August', 'September', 'October', 'November', 'December'];

// ---------------------------------------------------------------------------
// Words
// ---------------------------------------------------------------------------

/** 9 → "9:00": the hour of the day, as the reports are sent on the hour. */
export function hourLabel(hour: number): string {
  return `${hour}:00`;
}

/** 1 → "1st", 22 → "22nd", 13 → "13th". */
export function ordinal(n: number): string {
  const tens = n % 100;
  if (tens >= 11 && tens <= 13) return `${n}th`;
  return `${n}${({ 1: 'st', 2: 'nd', 3: 'rd' } as Record<number, string>)[n % 10] ?? 'th'}`;
}

/** "Every Monday at 9:00", "On the 1st of each month at 6:00", "Every day at 7:00". */
export function scheduleWords(s: Pick<ReportSchedule, 'frequency' | 'weekday' | 'month_day' | 'hour'>): string {
  const at = `at ${hourLabel(s.hour)}`;
  if (s.frequency === 'weekly' && s.weekday) return `Every ${WEEKDAYS[s.weekday] ?? `day ${s.weekday}`} ${at}`;
  if (s.frequency === 'monthly' && s.month_day) return `On the ${ordinal(s.month_day)} of each month ${at}`;
  if (s.frequency === 'daily') return `Every day ${at}`;
  return `${humanize(s.frequency)} ${at}`;
}

/** What a report of this frequency covers. */
export function coversWords(frequency: ReportFrequency): string {
  return FREQUENCIES.find((f) => f.value === frequency)?.covers ?? '';
}

export function kindLabel(kind: ReportKind): string {
  return KINDS.find((k) => k.value === kind)?.label ?? humanize(kind);
}

/** "Payments, Refunds". */
export function objectsLabel(objects: readonly string[] = []): string {
  return objects.map((o) => EXPORT_OBJECTS.find((x) => x.value === o)?.label ?? humanize(o)).join(', ');
}

export function formatLabel(format?: string): string {
  return FORMATS.find((f) => f.value === format)?.label ?? (format ? format.toUpperCase() : 'CSV');
}

/** A calendar day: year, month 1–12, day of the month, weekday 1 (Monday) to 7 (Sunday). */
interface Day {
  y: number;
  m: number;
  d: number;
  wd: number;
}

const SHORT_WEEKDAYS = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'];

/** The day and time of an instant in a time zone. */
function clockIn(ts: number, tz: string): Day & { hour: number; minute: number } {
  const f = new Intl.DateTimeFormat('en-US', {
    timeZone: tz,
    year: 'numeric',
    month: 'numeric',
    day: 'numeric',
    weekday: 'short',
    hour: 'numeric',
    minute: '2-digit',
    hourCycle: 'h23',
  });
  const p = Object.fromEntries(f.formatToParts(ts).map((x) => [x.type, x.value]));
  return {
    y: Number(p.year),
    m: Number(p.month),
    d: Number(p.day),
    wd: SHORT_WEEKDAYS.indexOf(p.weekday ?? '') + 1,
    hour: Number(p.hour) % 24,
    minute: Number(p.minute),
  };
}

/** The calendar day y-m-d; a day or month out of range rolls over (day 0 is the last of the month before). */
function dayOf(y: number, m: number, d: number): Day {
  const t = new Date(Date.UTC(y, m - 1, d));
  return { y: t.getUTCFullYear(), m: t.getUTCMonth() + 1, d: t.getUTCDate(), wd: ((t.getUTCDay() + 6) % 7) + 1 };
}

const serial = (x: Day) => Date.UTC(x.y, x.m - 1, x.d) / 86_400_000;
const short = (x: Day) => `${x.d} ${MONTHS[x.m - 1]!.slice(0, 3)}`;

/** The days from `a` to `b`, both included, in words: a day, a week, a calendar month or a range. */
function daysWords(a: Day, b: Day): string {
  const days = serial(b) - serial(a) + 1;
  if (days <= 1) return `${WEEKDAYS[a.wd]} ${a.d} ${MONTHS[a.m - 1]} ${a.y}`;
  if (a.d === 1 && b.m === a.m && b.y === a.y && dayOf(b.y, b.m, b.d + 1).d === 1) return `${MONTHS[a.m - 1]} ${a.y}`;
  return a.y === b.y ? `${short(a)} – ${short(b)} ${b.y}` : `${short(a)} ${a.y} – ${short(b)} ${b.y}`;
}

/**
 * The period of a report, [from, to), in words in the account's time zone: "Monday 14 December 2026",
 * "7 Dec – 13 Dec 2026" or "November 2026", as the e-mail says it.
 */
export function periodWords(from: string, to: string, tz: string): string {
  const a = clockIn(Date.parse(from), tz);
  const b = clockIn(Math.max(Date.parse(from), Date.parse(to) - 1), tz);
  return daysWords(a, b);
}

/** The last complete period at `now`: what "Send now" sends. */
export function lastPeriodWords(frequency: ReportFrequency, tz: string, now: Date = new Date()): string {
  const t = clockIn(now.getTime(), tz);
  if (frequency === 'weekly') {
    const monday = t.d - (t.wd - 1);
    return daysWords(dayOf(t.y, t.m, monday - 7), dayOf(t.y, t.m, monday - 1));
  }
  if (frequency === 'monthly') return daysWords(dayOf(t.y, t.m - 1, 1), dayOf(t.y, t.m, 0));
  const yesterday = dayOf(t.y, t.m, t.d - 1);
  return daysWords(yesterday, yesterday);
}

/** "Mon 14 Dec 2026, 9:00" in a time zone. */
export function formatInZone(ts: string | null | undefined, tz: string): string {
  if (!ts) return '—';
  const at = Date.parse(ts);
  if (Number.isNaN(at)) return ts;
  const c = clockIn(at, tz);
  return `${SHORT_WEEKDAYS[c.wd - 1]} ${c.d} ${MONTHS[c.m - 1]!.slice(0, 3)} ${c.y}, ${c.hour}:${String(c.minute).padStart(2, '0')}`;
}

/** "14 December 2026" in a time zone. */
export function dateInZone(ts: string, tz: string): string {
  const c = clockIn(Date.parse(ts), tz);
  return `${c.d} ${MONTHS[c.m - 1]} ${c.y}`;
}

// ---------------------------------------------------------------------------
// Who may receive a report
// ---------------------------------------------------------------------------

/**
 * Why a member is not among those who may receive a kind of report (the server's list decides), in the
 * words of their role. A summary needs analytics:read, which every role has; an export needs
 * exports:write (owner, admin, finance, auditor).
 */
export function whyNot(member: { role: Role }, kind: ReportKind, env: Environment): string {
  if (kind === 'export' && !can(member.role, 'exports', env)) return `Cannot receive exports: the ${humanize(member.role)} role cannot make exports.`;
  return 'Cannot receive this report.';
}

// ---------------------------------------------------------------------------
// The form
// ---------------------------------------------------------------------------

export interface ReportDraft {
  name: string;
  kind: 'summary' | 'export';
  frequency: 'daily' | 'weekly' | 'monthly';
  weekday: number;
  monthDay: number;
  hour: number;
  currency: string;
  objects: string[];
  format: 'csv' | 'jsonl';
  recipients: string[];
}

/** `currency` '' is the account's currency, whatever it is when a report is sent. */
export function emptyDraft(recipients: string[] = []): ReportDraft {
  return { name: '', kind: 'summary', frequency: 'weekly', weekday: 1, monthDay: 1, hour: 9, currency: '', objects: ['payments', 'refunds'], format: 'csv', recipients };
}

/** The form of a saved schedule. A summary without a currency is in the account's currency (''). */
export function draftOf(s: ReportSchedule): ReportDraft {
  return {
    name: s.name,
    kind: s.kind === 'export' ? 'export' : 'summary',
    frequency: s.frequency === 'daily' ? 'daily' : s.frequency === 'monthly' ? 'monthly' : 'weekly',
    weekday: s.weekday ?? 1,
    monthDay: s.month_day ?? 1,
    hour: s.hour,
    currency: s.currency ?? '',
    objects: [...(s.objects ?? [])],
    format: s.format === 'jsonl' ? 'jsonl' : 'csv',
    recipients: [...s.recipients],
  };
}

/** The objects in the order the API lists them. */
const ordered = (objects: readonly string[]) => EXPORT_OBJECTS.map((o) => o.value as string).filter((o) => objects.includes(o));
const sameSet = (a: readonly string[], b: readonly string[]) => a.length === b.length && a.every((x) => b.includes(x));

export function createBody(d: ReportDraft): ReportScheduleCreateRequest {
  const body: ReportScheduleCreateRequest = { name: d.name.trim(), kind: d.kind, frequency: d.frequency, hour: d.hour, recipients: [...d.recipients] };
  if (d.frequency === 'weekly') body.weekday = d.weekday;
  if (d.frequency === 'monthly') body.month_day = d.monthDay;
  if (d.kind === 'summary') {
    if (d.currency) body.currency = d.currency;
  } else {
    body.objects = ordered(d.objects);
    body.format = d.format;
  }
  return body;
}

/**
 * Only what changed. A new frequency takes its day with it: the day of the old one does not carry over.
 * Currency '' goes back to the account's currency.
 */
export function updateBody(d: ReportDraft, s: ReportSchedule): ReportScheduleUpdateRequest {
  const before = draftOf(s);
  const body: ReportScheduleUpdateRequest = {};
  if (d.name.trim() !== s.name) body.name = d.name.trim();
  if (d.frequency !== s.frequency) {
    body.frequency = d.frequency;
    if (d.frequency === 'weekly') body.weekday = d.weekday;
    if (d.frequency === 'monthly') body.month_day = d.monthDay;
  } else if (d.frequency === 'weekly' && d.weekday !== s.weekday) body.weekday = d.weekday;
  else if (d.frequency === 'monthly' && d.monthDay !== s.month_day) body.month_day = d.monthDay;
  if (d.hour !== s.hour) body.hour = d.hour;
  if (d.kind === 'summary' && d.currency !== before.currency) body.currency = d.currency;
  if (d.kind === 'export') {
    if (!sameSet(d.objects, before.objects)) body.objects = ordered(d.objects);
    if (d.format !== before.format) body.format = d.format;
  }
  if (!sameSet(d.recipients, s.recipients)) body.recipients = [...d.recipients];
  return body;
}

/** The fields of the form, by their names in the API, so that the server's refusals land next to them. */
export const FIELDS = ['name', 'kind', 'frequency', 'weekday', 'month_day', 'hour', 'currency', 'objects', 'format', 'recipients'] as const;
export type FieldName = (typeof FIELDS)[number];

export function errorPlace(param: string | null | undefined): FieldName | null {
  if (!param) return null;
  const name = param.replace(/\[\d+\]$/, '');
  return (FIELDS as readonly string[]).includes(name) ? (name as FieldName) : null;
}

/** Problems that the form finds before it is sent. `blocked`: recipients who cannot receive this kind. */
export function readDraft(d: ReportDraft, blocked: readonly string[] = []): Partial<Record<FieldName, string>> {
  const errors: Partial<Record<FieldName, string>> = {};
  const name = d.name.trim();
  if (!name) errors.name = 'Enter a name.';
  else if (name.length > MAX_NAME) errors.name = `At most ${MAX_NAME} characters.`;
  if (d.kind === 'export' && d.objects.length === 0) errors.objects = 'Choose at least one kind of record.';
  if (d.recipients.length === 0) errors.recipients = 'Choose at least one member.';
  else if (d.recipients.length > MAX_RECIPIENTS) errors.recipients = `Choose at most ${MAX_RECIPIENTS} members.`;
  else if (d.recipients.some((r) => blocked.includes(r))) errors.recipients = 'Remove the members who cannot receive this report.';
  return errors;
}

/** Why an export of a report cannot be downloaded now, or null when it can. */
export function exportProblem(e: Pick<DataExport, 'status' | 'expires_at' | 'failure_message'>, tz: string, now: Date = new Date()): string | null {
  const expired = e.status === 'expired' || (e.expires_at !== undefined && Date.parse(e.expires_at) <= now.getTime());
  if (expired) return e.expires_at ? `This export expired on ${dateInZone(e.expires_at, tz)}. It cannot be downloaded any more.` : 'This export has expired. It cannot be downloaded any more.';
  if (e.status === 'completed') return null;
  if (e.status === 'failed') return `The export failed${e.failure_message ? `: ${e.failure_message}` : '.'}`;
  return 'The export is still being made. Try again in a minute.';
}

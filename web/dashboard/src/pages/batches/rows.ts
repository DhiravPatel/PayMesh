import { isApiError } from '../../api/errors';
import type { BatchInput, PaymentLinkInput } from '../../api/endpoints';
import type { BatchRefundRow, BatchType } from '../../api/types';
import { CsvError, parseCsv } from '../../lib/csv';
import { sentence } from '../../lib/format';
import { amountHelp, parseMajorToMinor } from '../../lib/money';
import { REFUND_REASONS } from '../../lib/queries';
import { LINK_REFERENCE, REFERENCE_HELP } from '../links/linkForm';

export const TYPE_LABELS: Record<BatchType, string> = { payment_links: 'Payment links', refunds: 'Refunds' };

export const MAX_ROWS = 1000;
/** The server takes JSON up to this size. */
export const MAX_BYTES = 256 * 1024;

/** The columns of a file, with what to write in them. */
export const COLUMNS: Record<BatchType, { name: string; help: string; example: string }[]> = {
  payment_links: [
    { name: 'amount', help: 'What the customer pays. Every row needs it.', example: '499.00' },
    { name: 'currency', help: 'Empty: your account’s currency.', example: 'INR' },
    { name: 'description', help: 'The customer sees it.', example: 'Invoice 7' },
    { name: 'reference', help: 'Your own reference. No two links can have the same one.', example: 'INV-7' },
    { name: 'email', help: 'The customer’s e-mail. Live links are e-mailed to it.', example: 'ann@example.com' },
    { name: 'phone', help: 'The customer’s phone number with its country code.', example: '+919876543210' },
    { name: 'expires_on', help: 'The last day the link can be paid.', example: '2027-03-31' },
    { name: 'max_uses', help: 'How many payments the link takes. Empty: no limit.', example: '1' },
  ],
  refunds: [
    { name: 'payment_id', help: 'The payment to refund. Give this or order_id.', example: 'pay_01JDA6S4W5Y7' },
    { name: 'order_id', help: 'Your order whose payment is refunded.', example: 'ORDER-1042' },
    { name: 'amount', help: 'Empty: everything that can still be refunded.', example: '250.00' },
    { name: 'reason', help: REFUND_REASONS.join(', ') + '.', example: 'requested_by_customer' },
    { name: 'refund_reference', help: 'Your own reference. No two refunds can have the same one.', example: 'RET-88' },
    { name: 'reverse_transfers', help: 'yes: the recipients of a split payment give their share of the refund back. Empty or no: you bear all of it.', example: 'yes' },
  ],
};

/** What is known of the payment a refund names. */
export type PaymentLookup = { currency: string } | { problem: string };

export interface SheetContext {
  /** The account's default currency. */
  currency: string;
  now: number;
  /** When a day (YYYY-MM-DD) ends in the account's time zone. */
  endOfDay: (day: string) => string | undefined;
  /** The payment of a refund, by the row's lookup; undefined while it is not known yet. */
  payment?: (key: string) => PaymentLookup | undefined;
}

export interface SheetRow {
  /** From 1, as the API numbers rows. */
  number: number;
  /** The text of each column of the file. */
  cells: Record<string, string>;
  problems: string[];
  /** What is sent, once the row has no problem. */
  body?: PaymentLinkInput | BatchRefundRow;
  amount?: number;
  currency?: string;
  /** The payment whose currency is needed: a refund's amount is in the currency of its payment. */
  lookup?: string;
}

export interface Sheet {
  /** Why the file as a whole cannot be read. */
  error?: string;
  rows: SheetRow[];
}

/** What a yes-or-no cell says; spreadsheets write TRUE and FALSE. */
const YES_NO: Record<string, boolean> = { '': false, yes: true, true: true, '1': true, no: false, false: false, '0': false };
/** The row takes the payment's transfers back. */
export const takesBack = (r: SheetRow) => YES_NO[(r.cells.reverse_transfers ?? '').toLowerCase()] === true;

const PAYMENT_ID = /^pay_[0-9A-Za-z]+$/;
const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;
const YEAR = 366 * 86_400_000;

/** The key of a payment in SheetContext.payment. */
export const lookupKey = (r: { payment_id?: string; order_id?: string }) => (r.payment_id ? `id:${r.payment_id}` : `order:${r.order_id}`);

const fail = (error: string): Sheet => ({ error, rows: [] });

/** Reads a file of payment links or refunds: what each row asks for, or the problems with it. */
export function readSheet(type: BatchType, text: string, ctx: SheetContext): Sheet {
  if (!text.trim()) return { rows: [] };
  if (text.includes('\ufffd') || text.includes('\0')) {
    return fail('This is not a CSV file in UTF-8. In your spreadsheet, choose “Save as” or “Download”, then “CSV UTF-8”.');
  }
  let records: string[][];
  try {
    records = parseCsv(text);
  } catch (e) {
    if (e instanceof CsvError) return fail(e.message);
    throw e;
  }
  const known = COLUMNS[type].map((c) => c.name);
  const [header = [], ...lines] = records;
  const names = header.map((h) => h.trim().toLowerCase());
  // Spreadsheets leave empty columns at the end.
  while (names.length && names[names.length - 1] === '' && lines.every((l) => !l[names.length - 1]?.trim())) names.pop();
  const unknown = names.filter((n) => !known.includes(n));
  if (unknown.length > 0) {
    const list = unknown.map((n) => (n ? `“${n}”` : 'one without a name')).join(', ');
    return fail(`${unknown.length === 1 ? 'Unknown column' : 'Unknown columns'}: ${list}. The first line must name the columns. They can be: ${known.join(', ')}.`);
  }
  const twice = names.find((n, i) => names.indexOf(n) !== i);
  if (twice) return fail(`The column “${twice}” is there twice.`);
  if (type === 'payment_links' && !names.includes('amount')) return fail('The column “amount” is missing.');
  if (type === 'refunds' && !names.includes('payment_id') && !names.includes('order_id')) return fail('A column “payment_id” or “order_id” is missing.');

  const seen = new Map<string, number>();
  const whole = new Set<string>();
  const rows = lines.map((line, i): SheetRow => {
    const cells = Object.fromEntries(names.map((n, c) => [n, line[c]?.trim() ?? '']));
    const row: SheetRow = { number: i + 1, cells, problems: [] };
    if (line.slice(names.length).some((c) => c.trim())) row.problems.push('More cells than columns. Put a text with commas in quotes.');
    if (type === 'payment_links') readLink(row, ctx);
    else readRefund(row, ctx);
    for (const name of ['reference', 'refund_reference']) once(row, seen, name);
    if (type === 'refunds') oncePayment(row, seen, whole);
    if (row.problems.length > 0) delete row.body;
    return row;
  });
  return { rows };
}

/** No two rows may have the same reference. */
function once(row: SheetRow, seen: Map<string, number>, name: string): void {
  const v = row.cells[name];
  if (!v) return;
  const before = seen.get(`${name}:${v}`);
  if (before) row.problems.push(`The ${name} ${v} is also in row ${before}.`);
  else seen.set(`${name}:${v}`, row.number);
}

/** Two parts of one payment can be refunded, but not all of it and a part. */
function oncePayment(row: SheetRow, seen: Map<string, number>, whole: Set<string>): void {
  const { payment_id, order_id, amount } = row.cells;
  if (!payment_id === !order_id) return; // has a problem already
  const key = lookupKey({ payment_id, order_id });
  const before = seen.get(`payment ${key}`);
  if (before && (!amount || whole.has(key))) row.problems.push(`This payment is also in row ${before}, and one of the two rows refunds all of it.`);
  seen.set(`payment ${key}`, row.number);
  if (!amount) whole.add(key);
}

function readAmount(row: SheetRow, currency: string): number | undefined {
  const amount = parseMajorToMinor(row.cells.amount ?? '', currency);
  if (amount) return amount;
  row.problems.push(row.cells.amount ? `${amountHelp(currency)}.` : 'The amount is missing.');
  return undefined;
}

function readLink(row: SheetRow, ctx: SheetContext): void {
  const c = row.cells;
  const bad = (message: string) => row.problems.push(message);
  const currency = c.currency ? c.currency.toUpperCase() : ctx.currency;
  if (/^[A-Z]{3}$/.test(currency)) row.currency = currency;
  else bad('Enter a currency of three letters, such as INR.');
  if (row.currency || !c.amount) row.amount = readAmount(row, currency);
  if ((c.description?.length ?? 0) > 255) bad('The description can have at most 255 characters.');
  if (c.reference && !LINK_REFERENCE.test(c.reference)) bad(`The reference can have ${REFERENCE_HELP.charAt(0).toLowerCase()}${REFERENCE_HELP.slice(1)}.`);
  if (c.email && !EMAIL.test(c.email)) bad('This e-mail address is not valid.');
  const digits = c.phone?.replace(/\D/g, '').length ?? 0;
  if (c.phone && (!/^\+?[\d\s().-]+$/.test(c.phone) || digits < 6 || digits > 15)) bad('Enter the phone number with its country code, such as +919876543210.');
  let expires: string | undefined;
  if (c.expires_on) {
    const day = Date.parse(`${c.expires_on}T00:00:00Z`);
    // A day such as 2027-02-31 does not come back the same.
    const real = /^\d{4}-\d\d-\d\d$/.test(c.expires_on) && !Number.isNaN(day) && new Date(day).toISOString().startsWith(c.expires_on);
    expires = real ? ctx.endOfDay(c.expires_on) : undefined;
    if (!expires) bad('Enter the day as year-month-day, such as 2027-03-31.');
    else if (Date.parse(expires) <= ctx.now + 60_000) bad('The day it expires is in the past.');
    else if (Date.parse(expires) > ctx.now + YEAR) bad('A link can be open for at most a year.');
  }
  if (c.max_uses && !/^[1-9]\d{0,8}$/.test(c.max_uses)) bad('Enter max_uses as a whole number, or leave it empty for no limit.');
  if (!row.amount) return;
  const notify = { ...(c.email ? { email: c.email } : {}), ...(c.phone ? { phone: c.phone } : {}) };
  row.body = {
    amount: row.amount,
    currency,
    ...(c.description ? { description: c.description } : {}),
    ...(c.reference ? { reference: c.reference } : {}),
    ...(c.email || c.phone ? { customer_notify: notify } : {}),
    ...(expires ? { expires_at: expires } : {}),
    ...(c.max_uses ? { max_uses: Number(c.max_uses) } : {}),
  };
}

function readRefund(row: SheetRow, ctx: SheetContext): void {
  const c = row.cells;
  const bad = (message: string) => row.problems.push(message);
  const named = c.payment_id ? { payment_id: c.payment_id } : { order_id: c.order_id };
  if (!c.payment_id && !c.order_id) bad('Give a payment_id or an order_id.');
  else if (c.payment_id && c.order_id) bad('Give either payment_id or order_id, not both.');
  else if (c.payment_id && !PAYMENT_ID.test(c.payment_id)) bad('A payment ID starts with pay_.');
  else if ((c.order_id?.length ?? 0) > 64) bad('The order_id can have at most 64 characters.');
  const reason = c.reason?.toLowerCase().replace(/[\s-]+/g, '_');
  if (reason && !REFUND_REASONS.includes(reason)) bad(`The reason can be: ${REFUND_REASONS.join(', ')}.`);
  if ((c.refund_reference?.length ?? 0) > 64) bad('The refund_reference can have at most 64 characters.');
  if (YES_NO[(c.reverse_transfers ?? '').toLowerCase()] === undefined) bad('Write yes or no in reverse_transfers, or leave it empty.');
  if (c.amount && row.problems.length === 0) {
    // 500 is 50000 minor units of a payment in rupees but 500 of one in yen.
    row.lookup = lookupKey(named);
    const p = ctx.payment?.(row.lookup);
    if (!p) return;
    if ('problem' in p) return void bad(p.problem);
    row.currency = p.currency;
    row.amount = readAmount(row, p.currency);
  }
  if (c.amount && !row.amount) return;
  row.body = {
    ...named,
    ...(row.amount ? { amount: row.amount, currency: row.currency } : {}),
    ...(reason ? { reason } : {}),
    ...(c.refund_reference ? { refund_reference: c.refund_reference } : {}),
    ...(takesBack(row) ? { reverse_transfers: true } : {}),
  };
}

/** The problems of rows that the server lists when it refuses a batch. */
export function serverProblems(e: unknown): Map<number, string[]> {
  const out = new Map<number, string[]>();
  const rows = isApiError(e) ? e.details?.rows : null;
  if (!Array.isArray(rows)) return out;
  for (const r of rows as { row?: unknown; message?: unknown }[]) {
    if (typeof r?.row !== 'number' || typeof r.message !== 'string') continue;
    out.set(r.row, [...(out.get(r.row) ?? []), sentence(r.message)]);
  }
  return out;
}

/** The total of the rows with an amount, per currency. */
export function totals(rows: SheetRow[]): { currency: string; amount: bigint }[] {
  const sum = new Map<string, bigint>();
  for (const r of rows) if (r.amount && r.currency) sum.set(r.currency, (sum.get(r.currency) ?? 0n) + BigInt(r.amount));
  return [...sum].map(([currency, amount]) => ({ currency, amount }));
}

/** The size of a request in bytes, as it is sent. */
export const bytesOf = (body: BatchInput) => new TextEncoder().encode(JSON.stringify(body)).length;

/** "42 payment links", "1 refund". */
export const countOf = (n: number, one: string, many = `${one}s`) => `${new Intl.NumberFormat().format(n)} ${n === 1 ? one : many}`;

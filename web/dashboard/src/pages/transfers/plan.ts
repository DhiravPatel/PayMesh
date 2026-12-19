import type { TransferPlanItem, TransferPlanStatus } from '../../api/types';
import { formatMoney, minorToDecimalString, parseMajorToMinor } from '../../lib/money';
import { MAX_DESCRIPTION, textError } from './transfer';

// Split plans: transfers PayMesh makes by itself once a payment is captured. Given on a payment link, a
// payment page or a subscription (or a payment or checkout session made through the API) and checked here as the server checks them.

export const PLAN_STATUSES: readonly TransferPlanStatus[] = ['pending', 'done', 'failed', 'skipped'];
export const MAX_PLAN_ROWS = 10;
export const MAX_HOLD_DAYS = 365;

export type ShareKind = 'percent' | 'amount';

export interface PlanRowDraft {
  /** Keeps a row's inputs when another row is removed. */
  key: number;
  recipient: string;
  /** A fixed amount or a percentage of the captured amount; always percent in percentOnly mode. */
  by: ShareKind;
  amount: string;
  percent: string;
  onHold: boolean;
  holdDays: string;
  description: string;
}

let rowKeys = 0;
export const emptyPlanRow = (): PlanRowDraft => ({
  key: ++rowKeys,
  recipient: '',
  by: 'percent',
  amount: '',
  percent: '',
  onHold: false,
  holdDays: '',
  description: '',
});

/** A row with a saved transfer, to change it. */
export const planRowOf = (it: TransferPlanItem, currency: string): PlanRowDraft => ({
  ...emptyPlanRow(),
  recipient: it.recipient_id,
  by: it.amount ? 'amount' : 'percent',
  amount: it.amount ? minorToDecimalString(it.amount, currency) : '',
  percent: it.percent ? String(it.percent) : '',
  onHold: Boolean(it.on_hold),
  holdDays: it.hold_days ? String(it.hold_days) : '',
  description: it.description ?? '',
});

export const PLAN_FIELDS = ['recipient_id', 'amount', 'percent', 'on_hold', 'hold_days', 'description'] as const;
export type PlanField = (typeof PLAN_FIELDS)[number];
export type PlanRowErrors = Partial<Record<PlanField, string>>;

/** A percentage in hundredths of a percent, or an error: above 0, at most 100, at most two decimals. */
export function readPercent(raw: string): number | string {
  const v = raw.trim();
  if (!v) return 'Enter a percent';
  if (!/^\d+(?:\.\d+)?$/.test(v)) return 'Enter a percent, such as 12.5';
  if (/\.\d{3,}$/.test(v)) return 'At most two decimals';
  const bps = Math.round(Number(v) * 100);
  if (bps <= 0 || bps > 10_000) return 'Above 0 and at most 100';
  return bps;
}

/** "12.5%" from hundredths of a percent. */
export const percentText = (bps: number) => `${(bps / 100).toLocaleString('en-IN', { maximumFractionDigits: 2 })}%`;

/** What a percentage of an amount comes to, rounded down to the minor unit as the server does. */
export const shareOf = (amount: number, bps: number) => Math.floor((amount * bps) / 10_000);

export interface PlanOptions {
  currency: string;
  /** Payments whose amount varies (subscriptions, payment pages, links paid in parts or at the customer's choice) take percentages only. */
  percentOnly?: boolean;
  /** The amount of each payment, when known: the transfers may not add up to more. */
  amount?: number | null;
  /** The connection of a recipient: a payment is captured at one, so its recipients are all of it. */
  connectionOf: (recipientId: string) => string | undefined;
  /** A connection's name, for the message. */
  connectionName?: (connectionId: string) => string;
}

export interface PlanCheck {
  body: TransferPlanItem[];
  errors: PlanRowErrors[];
  /** A problem of the whole plan (the percents add up to more than 100, …). */
  problem: string | null;
  /** The fixed amounts, and the percentages in hundredths of a percent. */
  fixed: number;
  bps: number;
  /** With a known amount: what the transfers come to, and what stays with the merchant. */
  toRecipients: number | null;
  kept: number | null;
  invalid: boolean;
}

/** Checks a split plan as the server does and gives the body to send. */
export function readPlan(rows: readonly PlanRowDraft[], o: PlanOptions): PlanCheck {
  const errors: PlanRowErrors[] = [];
  const body: TransferPlanItem[] = [];
  let fixed = 0;
  let bps = 0;
  let shares = 0; // the percentages, each rounded down
  let firstConn: string | undefined;
  for (const r of rows) {
    const e: PlanRowErrors = {};
    const conn = r.recipient ? o.connectionOf(r.recipient) : undefined;
    if (!r.recipient) e.recipient_id = 'Choose who receives this transfer';
    else if (conn && !firstConn) firstConn = conn;
    else if (conn && conn !== firstConn) {
      const name = o.connectionName?.(firstConn!) ?? firstConn!;
      e.recipient_id = `All recipients must be of one connection (${name}), where the payment is captured`;
    }
    const item: TransferPlanItem = { recipient_id: r.recipient };
    if (o.percentOnly || r.by === 'percent') {
      const p = readPercent(r.percent);
      if (typeof p === 'string') e.percent = p;
      else {
        bps += p;
        if (o.amount) shares += shareOf(o.amount, p);
        item.percent = p / 100;
      }
    } else {
      const raw = r.amount.trim();
      const amount = raw ? parseMajorToMinor(raw, o.currency) : null;
      if (!raw) e.amount = 'Enter an amount';
      else if (!amount) e.amount = `Enter an amount in ${o.currency}`;
      else {
        fixed += amount;
        item.amount = amount;
      }
    }
    if (r.onHold) item.on_hold = true;
    const days = r.holdDays.trim();
    if (days) {
      if (!r.onHold) e.hold_days = 'Only for a transfer on hold';
      else if (!/^\d{1,3}$/.test(days) || Number(days) > MAX_HOLD_DAYS) e.hold_days = `Whole days from 0 to ${MAX_HOLD_DAYS}`;
      else if (Number(days) > 0) item.hold_days = Number(days);
    }
    const description = r.description.trim();
    const descError = textError(description, MAX_DESCRIPTION);
    if (descError) e.description = descError;
    if (description) item.description = description;
    errors.push(e);
    body.push(item);
  }
  let problem: string | null = null;
  const amount = o.amount ?? null;
  const toRecipients = amount ? fixed + shares : null;
  if (bps > 10_000) problem = `The percents add up to ${percentText(bps)}, more than 100%.`;
  else if (amount && fixed + shareOf(amount, bps) > amount) {
    problem = `The transfers come to ${formatMoney(fixed + shareOf(amount, bps), o.currency)}, more than the ${formatMoney(amount, o.currency)} of the payment.`;
  }
  const invalid = Boolean(problem) || errors.some((e) => Object.keys(e).length > 0) || rows.length === 0 || rows.length > MAX_PLAN_ROWS;
  return { body, errors, problem, fixed, bps, toRecipients, kept: amount && toRecipients !== null ? amount - toRecipients : null, invalid };
}

/**
 * Where a refusal of the server belongs, from its param: a row and field (transfers[2].percent), a row
 * (transfers[2]: give either amount or percent), or the whole plan (transfers).
 */
export function planErrorOf(param: string | null | undefined): { row: number | null; field: PlanField | null } | null {
  if (param === 'transfers') return { row: null, field: null };
  const m = /^transfers\[(\d+)\](?:\.([a-z_]+))?$/.exec(param ?? '');
  if (!m) return null;
  const field = m[2] && (PLAN_FIELDS as readonly string[]).includes(m[2]) ? (m[2] as PlanField) : null;
  return { row: Number(m[1]), field };
}

/** The share of a planned transfer: "12.5%" or "₹200.00", with what a percent comes to when the amount is known. */
export function planShareText(it: TransferPlanItem, currency: string, amount?: number | null): string {
  if (it.percent !== undefined && it.percent !== null) {
    const bps = Math.round(it.percent * 100);
    return amount ? `${percentText(bps)} (${formatMoney(shareOf(amount, bps), currency)})` : percentText(bps);
  }
  return formatMoney(it.amount ?? 0, currency);
}

/** "Until released", "Released 7 days after the transfer", or "No". */
export function planHoldText(it: Pick<TransferPlanItem, 'on_hold' | 'hold_days'>): string {
  if (!it.on_hold) return 'No';
  const d = it.hold_days ?? 0;
  if (d <= 0) return 'Until released';
  return `Released ${d} ${d === 1 ? 'day' : 'days'} after the transfer`;
}

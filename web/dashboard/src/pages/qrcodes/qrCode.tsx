import type { QRCode, QRCodeCreateRequest, QRCodeStatus, QRCodeUsage } from '../../api/types';
import { Badge } from '../../components/Badge';
import type { Tone } from '../../components/Icon';
import { formatCount, humanize, localInputToIso } from '../../lib/format';
import { amountHelp, formatMoney, parseMajorToMinor } from '../../lib/money';
import { useCan } from '../../lib/permissions';

export const QR_STATUSES: readonly QRCodeStatus[] = ['creating', 'active', 'closed', 'failed'];
export const QR_USAGES: readonly QRCodeUsage[] = ['multiple_use', 'single_use'];

export const USAGE_LABELS: Record<QRCodeUsage, string> = { multiple_use: 'Multiple use', single_use: 'Single use' };
export const usageLabel = (u: string) => USAGE_LABELS[u as QRCodeUsage] ?? humanize(u);

const STATUS_TONES: Record<string, Tone> = { creating: 'warning', active: 'success', closed: 'neutral', failed: 'danger' };
const STATUS_LABELS: Record<string, string> = { creating: 'Being made' };

/** A code's status: a closed code is over, not a success. */
export function QRStatusBadge({ status }: { status: string }) {
  return <Badge tone={STATUS_TONES[status] ?? 'neutral'}>{STATUS_LABELS[status] ?? humanize(status)}</Badge>;
}

export const CLOSE_REASONS: Record<string, string> = {
  paid: 'Paid: a single-use code closes with its payment',
  closed: 'Closed by your team or through the API',
  expired: 'Expired',
};

/** The amount of a code: fixed, or typed by the customer. */
export const amountOf = (c: Pick<QRCode, 'amount' | 'currency'>) => (c.amount ? formatMoney(c.amount, c.currency) : 'Customer chooses');

/** Codes ask for payments like payment links: payments:write or payment_links:write. */
export function useCanWriteQR(): boolean {
  const links = useCan('payment_links:manage');
  const pays = useCan('payments:manage');
  return links || pays;
}

/** A https address that is safe to link to; anything else is not shown as a link. */
export function safeHttpsUrl(url?: string): string | null {
  if (!url) return null;
  try {
    const u = new URL(url);
    return u.protocol === 'https:' ? u.href : null;
  } catch {
    return null;
  }
}

/** The image PayMesh drew, as a data: URL for <img>: an SVG in an image never runs scripts. */
export const svgDataUrl = (svg?: string) => (svg ? `data:image/svg+xml,${encodeURIComponent(svg)}` : null);

/** "₹250.00 from 2 payments". */
export const receivedText = (c: Pick<QRCode, 'amount_received' | 'currency' | 'payments_count'>) =>
  `${formatMoney(c.amount_received, c.currency)} from ${formatCount(c.payments_count)} ${c.payments_count === 1 ? 'payment' : 'payments'}`;

// ---------------- the create form ----------------

export const MAX_NAME = 40;
export const MAX_DESCRIPTION = 255;
export const MAX_REFERENCE = 64;
const MAX_LIFE_MS = 5 * 366 * 86_400_000;

export interface QRDraft {
  usage: QRCodeUsage;
  /** A fixed amount; always for single use. */
  fixed: boolean;
  amount: string;
  currency: string;
  name: string;
  description: string;
  reference: string;
  /** datetime-local. */
  expires: string;
}

export const emptyQR = (): QRDraft => ({
  usage: 'multiple_use',
  fixed: false,
  amount: '',
  currency: 'INR',
  name: '',
  description: '',
  reference: '',
  expires: '',
});

export const FORM_FIELDS = ['usage', 'amount', 'currency', 'name', 'description', 'reference', 'expires_at'] as const;
export type FormField = (typeof FORM_FIELDS)[number];

// eslint-disable-next-line no-control-regex -- the server refuses control characters
const CONTROL = /[\u0000-\u001f\u007f]/;

/** Checks a draft as the server does and gives the body to send. */
export function readQR(d: QRDraft, now = Date.now()): { body: QRCodeCreateRequest; errors: Partial<Record<FormField, string>> } {
  const errors: Partial<Record<FormField, string>> = {};
  const fixed = d.usage === 'single_use' || d.fixed;
  const amount = fixed ? parseMajorToMinor(d.amount, d.currency) : null;
  if (fixed && !d.amount.trim()) errors.amount = d.usage === 'single_use' ? 'A single-use code needs an amount' : 'Enter the amount, or let the customer choose it';
  else if (fixed && !amount) errors.amount = amountHelp(d.currency);
  const text = (field: FormField, v: string, max: number) => {
    if ([...v].length > max) errors[field] = `At most ${max} characters`;
    else if (CONTROL.test(v)) errors[field] = 'No line breaks or tabs';
  };
  const name = d.name.trim();
  const description = d.description.trim();
  const reference = d.reference.trim();
  text('name', name, MAX_NAME);
  text('description', description, MAX_DESCRIPTION);
  text('reference', reference, MAX_REFERENCE);
  const expires = localInputToIso(d.expires);
  if (d.expires && !expires) errors.expires_at = 'Enter a date and time';
  else if (expires && new Date(expires).getTime() <= now + 60_000) errors.expires_at = 'Choose a time at least a minute from now';
  else if (expires && new Date(expires).getTime() > now + MAX_LIFE_MS) errors.expires_at = 'Choose a time within five years';
  const body: QRCodeCreateRequest = {
    usage: d.usage,
    currency: d.currency,
    ...(fixed && amount ? { amount } : {}),
    ...(name ? { name } : {}),
    ...(description ? { description } : {}),
    ...(reference ? { reference } : {}),
    ...(expires ? { expires_at: expires } : {}),
  };
  return { body, errors };
}

/** The field of the form that a refusal of the server is about, if any. */
export function fieldOf(param: string | null | undefined): FormField | null {
  return param && (FORM_FIELDS as readonly string[]).includes(param) ? (param as FormField) : null;
}

import type { BankTransferMode, Payment, VirtualAccount, VirtualAccountCreateRequest, VirtualAccountReceiver, VirtualAccountStatus } from '../../api/types';
import { Badge } from '../../components/Badge';
import type { Tone } from '../../components/Icon';
import { formatCount, humanize, localInputToIso } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useCan } from '../../lib/permissions';

export const VA_STATUSES: readonly VirtualAccountStatus[] = ['creating', 'active', 'closed', 'failed'];
export const VA_RECEIVERS: readonly VirtualAccountReceiver[] = ['bank_account', 'vpa'];
export const TRANSFER_MODES: readonly BankTransferMode[] = ['NEFT', 'RTGS', 'IMPS', 'UPI'];

export const RECEIVER_LABELS: Record<VirtualAccountReceiver, string> = { bank_account: 'Bank account', vpa: 'UPI ID' };
export const receiverLabel = (r: string) => RECEIVER_LABELS[r as VirtualAccountReceiver] ?? humanize(r);
export const receiversText = (rs: readonly string[]) => (rs.length ? rs.map(receiverLabel).join(', ') : '—');

const STATUS_TONES: Record<string, Tone> = { creating: 'warning', active: 'success', closed: 'neutral', failed: 'danger' };
const STATUS_LABELS: Record<string, string> = { creating: 'Being opened' };
export const statusLabel = (s: string) => STATUS_LABELS[s] ?? humanize(s);

/** An account's status: a closed account is over, not a success. */
export function VAStatusBadge({ status }: { status: string }) {
  return <Badge tone={STATUS_TONES[status] ?? 'neutral'}>{statusLabel(status)}</Badge>;
}

export const CLOSE_REASONS: Record<string, string> = {
  closed: 'Closed by your team or through the API',
  expired: 'Expired',
  idle: 'Closed by the provider after long without credits',
};

/** Accounts take money like payment links: payments:write or payment_links:write, as QR codes. */
export function useCanWriteVA(): boolean {
  const links = useCan('payment_links:manage');
  const pays = useCan('payments:manage');
  return links || pays;
}

/** "•••• 6877": an account number in a list. */
export const maskAccount = (n?: string) => (n ? `•••• ${n.slice(-4)}` : '');

/** What an account is called on the page: its name, its reference or its id. */
export const titleOf = (a: Pick<VirtualAccount, 'id' | 'name' | 'reference'>) => a.name || a.reference || a.id;

/** "₹25,000.00 from 2 credits". */
export const receivedText = (a: Pick<VirtualAccount, 'amount_received' | 'currency' | 'payments_count'>) =>
  `${formatMoney(a.amount_received, a.currency)} from ${formatCount(a.payments_count)} ${a.payments_count === 1 ? 'credit' : 'credits'}`;

/** The payment details as plain text, for an invoice or an e-mail. */
export function paymentDetailsText(a: Pick<VirtualAccount, 'bank_account' | 'vpa'>): string {
  const blocks: string[] = [];
  const b = a.bank_account;
  if (b) {
    blocks.push(
      [
        'Pay by bank transfer (NEFT, RTGS or IMPS)',
        b.beneficiary_name ? `Beneficiary name: ${b.beneficiary_name}` : null,
        `Account number: ${b.account_number}`,
        `IFSC: ${b.ifsc}`,
        b.bank_name ? `Bank: ${b.bank_name}` : null,
      ]
        .filter(Boolean)
        .join('\n'),
    );
  }
  if (a.vpa) blocks.push(`Pay by UPI\nUPI ID: ${a.vpa}`);
  return blocks.join('\n\n');
}

/** The modes a sandbox account can be sent money by: bank modes with an account number, UPI with a UPI ID. */
export function modesOf(a: Pick<VirtualAccount, 'bank_account' | 'vpa'>): BankTransferMode[] {
  return TRANSFER_MODES.filter((m) => (m === 'UPI' ? Boolean(a.vpa) : Boolean(a.bank_account)));
}

export interface BankTransfer {
  mode?: string;
  payer_account_last4?: string;
  payer_ifsc?: string;
}

/** The bank transfer of a credit to a virtual account, from details.bank_transfer or its flat copies. */
export function bankTransferOf(p: Pick<Payment, 'payment_method'>): BankTransfer | null {
  const d = p.payment_method?.details;
  if (!d) return null;
  const t = d.bank_transfer ?? {};
  const out: BankTransfer = {
    mode: t.mode ?? d.transfer_mode,
    payer_account_last4: t.payer_account_last4 ?? d.payer_account_last4,
    payer_ifsc: t.payer_ifsc ?? d.payer_ifsc,
  };
  return d.bank_transfer || out.mode || out.payer_account_last4 || out.payer_ifsc ? out : null;
}

/** "From •••• 1234 · HDFC0000123", or the payer's masked UPI ID. */
export function payerOf(p: Pick<Payment, 'payment_method'>): string {
  const t = bankTransferOf(p);
  if (t) {
    const parts = [t.payer_account_last4 ? `•••• ${t.payer_account_last4}` : null, t.payer_ifsc ?? null].filter(Boolean);
    return parts.length ? parts.join(' · ') : '—';
  }
  const m = p.payment_method;
  const vpa = m?.details?.payer_vpa_masked;
  return m?.upi?.payer_vpa_masked ?? (typeof vpa === 'string' ? vpa : undefined) ?? '—';
}

/** NEFT, RTGS, IMPS, or UPI for a payment to the UPI ID. */
export function modeOf(p: Pick<Payment, 'payment_method'>): string {
  const t = bankTransferOf(p);
  if (t?.mode) return t.mode;
  if (p.payment_method?.type === 'upi') return 'UPI';
  return humanize(p.payment_method?.type) || '—';
}

// ---------------- the create form ----------------

export const MAX_NAME = 40;
export const MAX_DESCRIPTION = 255;
export const MAX_REFERENCE = 64;
const MAX_LIFE_MS = 5 * 366 * 86_400_000;
const CUSTOMER_ID = /^cus_[0-9A-Za-z]+$/;

export interface VADraft {
  /** An account number with IFSC. */
  bank: boolean;
  /** A UPI ID. */
  upi: boolean;
  customer: string;
  name: string;
  description: string;
  reference: string;
  /** datetime-local. */
  expires: string;
}

export const emptyVA = (customer = ''): VADraft => ({ bank: true, upi: false, customer, name: '', description: '', reference: '', expires: '' });

export const FORM_FIELDS = ['receivers', 'customer_id', 'name', 'description', 'reference', 'expires_at'] as const;
export type FormField = (typeof FORM_FIELDS)[number];

// eslint-disable-next-line no-control-regex -- the server refuses control characters
const CONTROL = /[\u0000-\u001f\u007f]/;

/** Checks a draft as the server does and gives the body to send. */
export function readVA(d: VADraft, now = Date.now()): { body: VirtualAccountCreateRequest; errors: Partial<Record<FormField, string>> } {
  const errors: Partial<Record<FormField, string>> = {};
  const receivers: VirtualAccountReceiver[] = [...(d.bank ? (['bank_account'] as const) : []), ...(d.upi ? (['vpa'] as const) : [])];
  if (receivers.length === 0) errors.receivers = 'Choose a bank account, a UPI ID or both';
  const customer = d.customer.trim();
  if (customer && !customer.startsWith('cus_')) errors.customer_id = 'A customer ID starts with cus_';
  else if (customer && !CUSTOMER_ID.test(customer)) errors.customer_id = 'A customer ID has only letters and digits after cus_';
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
  const body: VirtualAccountCreateRequest = {
    receivers,
    ...(customer ? { customer_id: customer } : {}),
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

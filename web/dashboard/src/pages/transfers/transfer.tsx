import { useQuery } from '@tanstack/react-query';
import { transferRecipients, transfers } from '../../api/endpoints';
import { fetchAllPages } from '../../api/pagination';
import type {
  Payment,
  RefundTransferReversalStatus,
  Transfer,
  TransferInput,
  TransferRecipient,
  TransferRecipientCreateRequest,
  TransferRecipientStatus,
  TransferReversal,
  TransferReversalStatus,
  TransferStatus,
} from '../../api/types';
import { Badge } from '../../components/Badge';
import type { Tone } from '../../components/Icon';
import { formatDateTime, humanize, localInputToIso } from '../../lib/format';
import { parseMajorToMinor } from '../../lib/money';
import { useCan } from '../../lib/permissions';

export const TRANSFER_STATUSES: readonly TransferStatus[] = ['creating', 'pending', 'processed', 'failed', 'partially_reversed', 'reversed'];
export const RECIPIENT_STATUSES: readonly TransferRecipientStatus[] = ['active', 'disabled'];
export const REVERSAL_STATUSES: readonly TransferReversalStatus[] = ['creating', 'succeeded', 'failed'];
export const REFUND_REVERSAL_STATUSES: readonly RefundTransferReversalStatus[] = ['pending', 'reversing', 'done', 'failed', 'skipped'];

const TRANSFER_TONES: Record<string, Tone> = {
  creating: 'warning',
  pending: 'warning',
  processed: 'success',
  failed: 'danger',
  partially_reversed: 'info',
  reversed: 'neutral',
};
const TRANSFER_LABELS: Record<string, string> = { creating: 'Being confirmed' };
export const transferStatusLabel = (s: string) => TRANSFER_LABELS[s] ?? humanize(s);

/** A transfer's status: creating is "being confirmed", a reversed transfer is over, not a failure. */
export function TransferStatusBadge({ status }: { status: string }) {
  return <Badge tone={TRANSFER_TONES[status] ?? 'neutral'}>{transferStatusLabel(status)}</Badge>;
}

const REVERSAL_TONES: Record<string, Tone> = { creating: 'warning', succeeded: 'success', failed: 'danger' };
const REVERSAL_LABELS: Record<string, string> = { creating: 'Being confirmed' };
export function ReversalStatusBadge({ status }: { status: string }) {
  return <Badge tone={REVERSAL_TONES[status] ?? 'neutral'}>{REVERSAL_LABELS[status] ?? humanize(status)}</Badge>;
}

const REFUND_REVERSAL_TONES: Record<string, Tone> = { pending: 'warning', reversing: 'warning', done: 'success', failed: 'danger', skipped: 'neutral' };
/** What became of the transfers a refund takes back (reverse_transfers). */
export function RefundReversalStatusBadge({ status }: { status: string }) {
  return <Badge tone={REFUND_REVERSAL_TONES[status] ?? 'neutral'}>{humanize(status)}</Badge>;
}

export function RecipientStatusBadge({ status }: { status: string }) {
  return <Badge tone={status === 'active' ? 'success' : 'neutral'}>{humanize(status)}</Badge>;
}

/** Adding, renaming, disabling and enabling recipients: a destination for money needs connections:write. */
export const useCanManageRecipients = () => useCan('connections:manage');

/** Transfers, reversals, holds and releases: payments:write. */
export const useCanTransfer = () => useCan('payments:manage');

/** Every recipient of the account and mode (bounded), for names, filters and pickers. */
export function useRecipients(enabled = true) {
  const q = useQuery({
    queryKey: ['transfer_recipients', 'all'],
    queryFn: () => fetchAllPages<TransferRecipient>((c) => transferRecipients.list(c)),
    staleTime: 30_000,
    enabled,
  });
  const byId = new Map((q.data ?? []).map((r) => [r.id, r]));
  return { ...q, list: q.data ?? [], get: (id: string) => byId.get(id), name: (id: string) => byId.get(id)?.name ?? id };
}

/** The transfers of a payment (bounded): its Transfers section, its refund form and its refunds share them. */
export const transfersOfPayment = (paymentId: string) => ({
  queryKey: ['transfers', 'of_payment', paymentId],
  queryFn: () => fetchAllPages<Transfer>((c) => transfers.list({ ...c, payment_id: paymentId })),
});

/** A refund can take back a share of a transfer that did not fail and is not reversed in full. */
export const hasShareToTakeBack = (t: Pick<Transfer, 'status'>) => t.status !== 'failed' && t.status !== 'reversed';

/** What a transfer still holds at the recipient: its amount less what was taken back. */
export const keptOf = (t: Pick<Transfer, 'amount' | 'amount_reversed'>) => Math.max(t.amount - t.amount_reversed, 0);

/**
 * What can still be reversed: what the recipient keeps, less reversals the provider has not confirmed yet
 * (the server counts those too).
 */
export function leftToReverse(t: Pick<Transfer, 'amount' | 'amount_reversed'>, reversals: readonly Pick<TransferReversal, 'amount' | 'status'>[]): number {
  const pending = reversals.filter((r) => r.status === 'creating').reduce((s, r) => s + r.amount, 0);
  return Math.max(keptOf(t) - pending, 0);
}

export const canReverse = (t: Pick<Transfer, 'status'>) => t.status === 'processed' || t.status === 'partially_reversed';
/** The provider holds or releases only a transfer it has made: pending or processed. */
export const canChangeHold = (t: Pick<Transfer, 'status'>) =>
  t.status === 'pending' || t.status === 'processed' || t.status === 'partially_reversed';

/**
 * What is left of a payment to transfer: the captured amount less the transfers that did not fail, plus what
 * was reversed of them (it may be transferred again). As the server counts it.
 */
export function leftToTransfer(p: Pick<Payment, 'amount_captured'>, ts: readonly Pick<Transfer, 'status' | 'amount' | 'amount_reversed'>[]): number {
  const used = ts.filter((t) => t.status !== 'failed').reduce((s, t) => s + keptOf(t), 0);
  return Math.max(p.amount_captured - used, 0);
}

/** A payment can be transferred once captured, and never once a refund has started (providers refuse it). */
export function transferable(p: Pick<Payment, 'status' | 'amount_captured' | 'amount_refunded' | 'amount_refund_pending'>): boolean {
  return p.status === 'succeeded' && p.amount_captured > 0 && p.amount_refunded === 0 && p.amount_refund_pending === 0;
}

/** "Until 14 Dec 2026, 10:30", "Until released", or "No". */
export function holdText(t: Pick<Transfer, 'on_hold' | 'hold_until'>): string {
  if (!t.on_hold) return 'No';
  return t.hold_until ? `Until ${formatDateTime(t.hold_until)}` : 'Until released';
}

// eslint-disable-next-line no-control-regex -- the server refuses control characters
const CONTROL = /[\u0000-\u001f\u007f]/;
const MAX_HOLD_MS = 365 * 86_400_000;

export function textError(v: string, max: number, required = false): string | undefined {
  if (required && !v) return 'Required';
  if ([...v].length > max) return `At most ${max} characters`;
  if (CONTROL.test(v)) return 'No line breaks or tabs';
  return undefined;
}

/** A hold-until time: more than a minute ahead and within a year, as the server checks it. */
export function holdUntilError(iso: string | undefined, raw: string, now = Date.now()): string | undefined {
  if (raw && !iso) return 'Enter a date and time';
  if (!iso) return undefined;
  const at = new Date(iso).getTime();
  if (at <= now + 60_000) return 'Choose a time at least a minute from now';
  if (at > now + MAX_HOLD_MS) return 'Choose a time within a year';
  return undefined;
}

// ---------------- the transfer form of a payment ----------------

export const MAX_ROWS = 10;
export const MAX_DESCRIPTION = 255;

export interface RowDraft {
  /** Keeps a row's inputs when another row is removed. */
  key: number;
  recipient: string;
  amount: string;
  onHold: boolean;
  /** datetime-local. */
  holdUntil: string;
  description: string;
}

let rowKeys = 0;
export const emptyRow = (): RowDraft => ({ key: ++rowKeys, recipient: '', amount: '', onHold: false, holdUntil: '', description: '' });

export const ROW_FIELDS = ['recipient_id', 'amount', 'on_hold', 'hold_until', 'description'] as const;
export type RowField = (typeof ROW_FIELDS)[number];
export type RowErrors = Partial<Record<RowField, string>>;

/** Checks the rows as the server does and gives the body to send. */
export function readRows(
  rows: readonly RowDraft[],
  currency: string,
  left: number,
  now = Date.now(),
): { body: TransferInput[]; errors: RowErrors[]; total: number; overLeft: boolean } {
  const errors: RowErrors[] = [];
  const body: TransferInput[] = [];
  let total = 0;
  for (const r of rows) {
    const e: RowErrors = {};
    if (!r.recipient) e.recipient_id = 'Choose who receives this transfer';
    const amount = r.amount.trim() ? parseMajorToMinor(r.amount, currency) : null;
    if (!r.amount.trim()) e.amount = 'Enter an amount';
    else if (!amount) e.amount = `Enter an amount in ${currency}`;
    if (amount) total += amount;
    const until = r.onHold ? localInputToIso(r.holdUntil) : undefined;
    const holdError = r.onHold ? holdUntilError(until, r.holdUntil, now) : undefined;
    if (holdError) e.hold_until = holdError;
    const description = r.description.trim();
    const descError = textError(description, MAX_DESCRIPTION);
    if (descError) e.description = descError;
    errors.push(e);
    body.push({
      recipient_id: r.recipient,
      amount: amount ?? 0,
      ...(r.onHold ? { on_hold: true } : {}),
      ...(until ? { hold_until: until } : {}),
      ...(description ? { description } : {}),
    });
  }
  return { body, errors, total, overLeft: total > left };
}

/** The row and field of a refusal of the server, from its param (transfers[2].amount). */
export function rowFieldOf(param: string | null | undefined): { row: number; field: RowField } | null {
  const m = /^transfers\[(\d+)\]\.([a-z_]+)$/.exec(param ?? '');
  if (!m || !(ROW_FIELDS as readonly string[]).includes(m[2]!)) return null;
  return { row: Number(m[1]), field: m[2] as RowField };
}

// ---------------- the recipient form ----------------

export const MAX_NAME = 100;
export const MAX_REFERENCE = 64;
const PROVIDER_ACCOUNT = /^[A-Za-z0-9_-]{3,64}$/;

export interface RecipientDraft {
  providerAccountId: string;
  name: string;
  reference: string;
  connection: string;
}

export const emptyRecipient = (): RecipientDraft => ({ providerAccountId: '', name: '', reference: '', connection: '' });

export const RECIPIENT_FIELDS = ['provider_account_id', 'name', 'reference', 'connection_id'] as const;
export type RecipientField = (typeof RECIPIENT_FIELDS)[number];

/** Checks a recipient as the server does and gives the body to send. */
export function readRecipient(d: RecipientDraft): { body: TransferRecipientCreateRequest; errors: Partial<Record<RecipientField, string>> } {
  const errors: Partial<Record<RecipientField, string>> = {};
  const account = d.providerAccountId.trim();
  if (!account) errors.provider_account_id = 'Enter the provider’s account ID';
  else if (!PROVIDER_ACCOUNT.test(account)) errors.provider_account_id = '3 to 64 letters, digits, _ or -, such as acc_GRWKk7qQsLnDjX';
  const name = d.name.trim();
  const reference = d.reference.trim();
  const nameError = textError(name, MAX_NAME, true);
  if (nameError) errors.name = nameError;
  const refError = textError(reference, MAX_REFERENCE);
  if (refError) errors.reference = refError;
  const body: TransferRecipientCreateRequest = {
    provider_account_id: account,
    name,
    ...(reference ? { reference } : {}),
    ...(d.connection ? { connection_id: d.connection } : {}),
  };
  return { body, errors };
}

export function recipientFieldOf(param: string | null | undefined): RecipientField | null {
  return param && (RECIPIENT_FIELDS as readonly string[]).includes(param) ? (param as RecipientField) : null;
}

/** A recipient's name for a rename, checked as the server does. */
export const nameError = (name: string) => textError(name.trim(), MAX_NAME, true);

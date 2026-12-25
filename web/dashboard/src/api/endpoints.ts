import { api } from './client';
import type { Query, RequestOptions } from './client';
import type * as T from './types';

/**
 * Typed wrappers for every route in IMPLEMENTATION_NOTES.md §2 that the dashboard uses.
 * Every mutating wrapper takes an optional idempotency key so a UI action can reuse its key
 * when the same action is retried.
 */

const enc = encodeURIComponent;
const k = (idempotencyKey?: string): RequestOptions => (idempotencyKey ? { idempotencyKey } : {});

export interface PageParams {
  limit?: number;
  starting_after?: string;
}

type ListQuery = PageParams & Query;

function list<R>(path: string, query?: ListQuery, signal?: AbortSignal) {
  return api.get<T.ListResponse<R>>(path, { query, signal });
}

// ---------------------------------------------------------------------------
// Auth
// ---------------------------------------------------------------------------
/** Calls made without a session (or that must not end one): no sign-in redirect, no re-auth dialog. */
const anonymous: RequestOptions = { skipAuthRedirect: true, skipReauth: true };

export const auth = {
  session: () => api.get<T.SessionResponse>('/v1/auth/session', { skipAuthRedirect: true }),
  login: (body: T.LoginRequest) => api.post<T.SessionResponse>('/v1/auth/login', body, anonymous),
  passkeyOptions: () => api.post<T.PasskeyOptionsResponse>('/v1/auth/passkey/options', {}, anonymous),
  passkeyLogin: (body: T.PasskeyLoginRequest) => api.post<T.SessionResponse>('/v1/auth/passkey/login', body, anonymous),
  logout: () => api.post<void>('/v1/auth/logout', undefined, anonymous),
  reauth: (body: T.ReauthRequest) => api.post<T.ReauthResponse>('/v1/auth/reauth', body, anonymous),
  changePassword: (body: { current_password: string; new_password: string }) =>
    api.post<void>('/v1/auth/password', body),
  /** Always 202 when e-mail is configured (no account enumeration); 503 when it is not; 429 when rate limited. */
  forgotPassword: (email: string) => api.post<Record<string, never>>('/v1/auth/password/forgot', { email }, anonymous),
  resetPassword: (body: T.ResetPasswordRequest) => api.post<void>('/v1/auth/password/reset', body, anonymous),
  mfaStatus: () => api.get<T.MfaStatus>('/v1/auth/mfa'),
  mfaSetup: () => api.post<T.MfaSetupResponse>('/v1/auth/mfa/setup'),
  mfaEnable: (totp_code: string) => api.post<T.MfaEnableResponse | undefined>('/v1/auth/mfa/enable', { totp_code }),
  /** Turns the authenticator app off (recent re-authentication required). */
  mfaDisable: () => api.post<void>('/v1/auth/mfa/disable', {}),
  /** Replaces every earlier recovery code (recent re-authentication required). */
  regenerateRecoveryCodes: () => api.post<T.RecoveryCodesResponse>('/v1/auth/mfa/recovery-codes', {}),
  /** passkey: ask for a discoverable credential with user verification, which can also sign in on its own. */
  webauthnRegisterOptions: (passkey: boolean) => api.post<T.WebAuthnRegisterOptionsResponse>('/v1/auth/webauthn/register/options', { passkey }),
  webauthnRegister: (body: T.WebAuthnRegisterRequest) => api.post<T.WebAuthnRegisterResponse>('/v1/auth/webauthn/register', body),
  deleteSecurityKey: (id: string) => api.delete<void>(`/v1/auth/webauthn/credentials/${enc(id)}`),
  sessions: () => api.get<T.ListResponse<T.DashboardSession>>('/v1/auth/sessions'),
  revokeSession: (id: string) => api.delete<void>(`/v1/auth/sessions/${enc(id)}`),
  acceptInvitation: (body: T.AcceptInvitationRequest) => api.post<void>('/v1/auth/invitations/accept', body, anonymous),
};

// ---------------------------------------------------------------------------
// Payments & refunds
// ---------------------------------------------------------------------------
export const payments = {
  list: (q: T.PaymentListFilters & ListQuery, signal?: AbortSignal) => list<T.Payment>('/v1/payments', q, signal),
  get: (id: string) =>
    api.get<T.Payment>(`/v1/payments/${enc(id)}`, { query: { 'expand[]': ['attempts', 'refunds'] } }),
  timeline: (id: string) => api.get<T.Timeline>(`/v1/payments/${enc(id)}/timeline`),
  capture: (id: string, amount?: number, key?: string) =>
    api.post<T.Payment>(`/v1/payments/${enc(id)}/capture`, amount === undefined ? {} : { amount }, k(key)),
  cancel: (id: string, reason: string, key?: string) =>
    api.post<T.Payment>(`/v1/payments/${enc(id)}/cancel`, { reason }, k(key)),
  sync: (id: string, key?: string) => api.post<T.Payment>(`/v1/payments/${enc(id)}/sync`, {}, k(key)),
  review: (id: string, decision: 'approve' | 'reject', key?: string) =>
    api.post<T.Payment>(`/v1/payments/${enc(id)}/review`, { decision }, k(key)),
  refund: (id: string, body: T.CreateRefundRequest, key?: string) =>
    api.post<T.Refund>(`/v1/payments/${enc(id)}/refunds`, body, k(key)),
};

export interface PaymentLinkInput {
  amount: number;
  currency: string;
  description?: string;
  expires_at?: string;
  max_uses?: number;
  customer_notify?: { email?: string; phone?: string };
  reference?: string;
  accept_partial?: boolean;
  min_partial_amount?: number;
  reminder_days?: number[];
  remind_before_expiry?: boolean;
  /** customer_choice: amount is the suggestion, within min_amount and max_amount. Not with accept_partial. */
  amount_type?: 'fixed' | 'customer_choice';
  min_amount?: number;
  max_amount?: number;
  /** Up to four amounts within the bounds. */
  presets?: number[];
  /** A split plan passed to every payment of the link (payment_links:write, as the link). */
  transfers?: T.TransferPlanItem[];
}

/** PATCH /v1/payment_links/{id}: absent fields are kept, null clears. Amount, currency and methods never change. */
export interface PaymentLinkUpdate {
  description?: string;
  expires_at?: string | null;
  max_uses?: number | null;
  customer_notify?: { email: string } | null;
  reference?: string | null;
  min_partial_amount?: number | null;
  reminder_days?: number[] | null;
  remind_before_expiry?: boolean;
  /** customer_choice links only. */
  min_amount?: number | null;
  max_amount?: number | null;
  presets?: number[] | null;
  /** Replaces the split plan; null ends it. */
  transfers?: T.TransferPlanItem[] | null;
}

export interface PaymentLinkFilters {
  status?: string;
  reference?: string;
  accept_partial?: boolean;
}

export const paymentLinks = {
  list: (q: PaymentLinkFilters & ListQuery = {}) => list<T.PaymentLink>('/v1/payment_links', q),
  get: (id: string) => api.get<T.PaymentLink>(`/v1/payment_links/${enc(id)}`, { query: { 'expand[]': ['qr_code'] } }),
  create: (body: PaymentLinkInput, key?: string) => api.post<T.PaymentLink>('/v1/payment_links', body, k(key)),
  update: (id: string, body: PaymentLinkUpdate, key?: string) => api.patch<T.PaymentLink>(`/v1/payment_links/${enc(id)}`, body, k(key)),
  /** Replaces the split plan; null ends it. */
  setTransfers: (id: string, transfers: T.TransferPlanItem[] | null, key?: string) =>
    api.patch<T.PaymentLink>(`/v1/payment_links/${enc(id)}`, { transfers }, k(key)),
  send: (id: string, key?: string) => api.post<T.PaymentLink>(`/v1/payment_links/${enc(id)}/send`, {}, k(key)),
  deactivate: (id: string, key?: string) => api.post<T.PaymentLink>(`/v1/payment_links/${enc(id)}/deactivate`, {}, k(key)),
  activate: (id: string, key?: string) => api.post<T.PaymentLink>(`/v1/payment_links/${enc(id)}/activate`, {}, k(key)),
};

export interface QRCodeFilters {
  status?: string;
  usage?: string;
  reference?: string;
}

export const qrCodes = {
  /** Lists leave out svg. */
  list: (q: QRCodeFilters & ListQuery = {}) => list<T.QRCode>('/v1/qr_codes', q),
  get: (id: string) => api.get<T.QRCode>(`/v1/qr_codes/${enc(id)}`),
  create: (body: T.QRCodeCreateRequest, key?: string) => api.post<T.QRCode>('/v1/qr_codes', body, k(key)),
  close: (id: string, key?: string) => api.post<T.QRCode>(`/v1/qr_codes/${enc(id)}/close`, {}, k(key)),
  /** Test mode, sandbox codes only. */
  testPayment: (id: string, body: T.QRCodeTestPaymentRequest, key?: string) => api.post<T.QRCode>(`/v1/qr_codes/${enc(id)}/test_payment`, body, k(key)),
};

export interface VirtualAccountFilters {
  status?: string;
  customer_id?: string;
  reference?: string;
}

export const virtualAccounts = {
  list: (q: VirtualAccountFilters & ListQuery = {}) => list<T.VirtualAccount>('/v1/virtual_accounts', q),
  get: (id: string) => api.get<T.VirtualAccount>(`/v1/virtual_accounts/${enc(id)}`),
  create: (body: T.VirtualAccountCreateRequest, key?: string) => api.post<T.VirtualAccount>('/v1/virtual_accounts', body, k(key)),
  close: (id: string, key?: string) => api.post<T.VirtualAccount>(`/v1/virtual_accounts/${enc(id)}/close`, {}, k(key)),
  /** Test mode, sandbox accounts only. */
  testTransfer: (id: string, body: T.VirtualAccountTestTransferRequest, key?: string) =>
    api.post<T.VirtualAccount>(`/v1/virtual_accounts/${enc(id)}/test_transfer`, body, k(key)),
};

export interface TransferRecipientFilters {
  status?: string;
  reference?: string;
}

export const transferRecipients = {
  list: (q: TransferRecipientFilters & ListQuery = {}) => list<T.TransferRecipient>('/v1/transfer_recipients', q),
  get: (id: string) => api.get<T.TransferRecipient>(`/v1/transfer_recipients/${enc(id)}`),
  create: (body: T.TransferRecipientCreateRequest, key?: string) => api.post<T.TransferRecipient>('/v1/transfer_recipients', body, k(key)),
  update: (id: string, body: T.TransferRecipientUpdateRequest, key?: string) =>
    api.patch<T.TransferRecipient>(`/v1/transfer_recipients/${enc(id)}`, body, k(key)),
};

export interface TransferFilters {
  status?: string;
  payment_id?: string;
  recipient_id?: string;
}

export const transfers = {
  list: (q: TransferFilters & ListQuery = {}) => list<T.Transfer>('/v1/transfers', q),
  get: (id: string) => api.get<T.Transfer>(`/v1/transfers/${enc(id)}`),
  /** Up to 10 transfers of one captured payment; answers with the transfers made. */
  create: (paymentId: string, body: T.TransferCreateRequest, key?: string) =>
    api.post<T.ListResponse<T.Transfer>>(`/v1/payments/${enc(paymentId)}/transfers`, body, k(key)),
  reversals: (id: string) => api.get<T.ListResponse<T.TransferReversal>>(`/v1/transfers/${enc(id)}/reversals`),
  reverse: (id: string, body: T.TransferReversalCreateRequest, key?: string) =>
    api.post<T.TransferReversal>(`/v1/transfers/${enc(id)}/reversals`, body, k(key)),
  hold: (id: string, body: T.TransferHoldRequest, key?: string) => api.post<T.Transfer>(`/v1/transfers/${enc(id)}/hold`, body, k(key)),
  release: (id: string, key?: string) => api.post<T.Transfer>(`/v1/transfers/${enc(id)}/release`, {}, k(key)),
  /** The split plan of a payment; 404 when it has none. */
  plan: (paymentId: string) => api.get<T.TransferPlan>(`/v1/payments/${enc(paymentId)}/transfer_plan`),
};

/** A period: from is included, to is not. */
export interface StatementFilters {
  from: string;
  to: string;
  recipient_id?: string;
}

/** Statements of recipients: what reached them and what was taken back. */
export const transferStatements = {
  entries: (q: StatementFilters & ListQuery) => list<T.TransferEntry>('/v1/transfer_entries', q),
  totals: (q: StatementFilters & { group_by?: 'recipient' | 'currency' } & ListQuery) => list<T.TransferTotal>('/v1/transfer_totals', q),
};

export const refunds = {
  list: (q: ListQuery & { payment_id?: string; status?: string }) => list<T.Refund>('/v1/refunds', q),
  get: (id: string) => api.get<T.Refund>(`/v1/refunds/${enc(id)}`),
  sync: (id: string, key?: string) => api.post<T.Refund>(`/v1/refunds/${enc(id)}/sync`, {}, k(key)),
  cancel: (id: string, key?: string) => api.post<T.Refund>(`/v1/refunds/${enc(id)}/cancel`, {}, k(key)),
  /** 404 for a refund made without reverse_transfers. */
  transferReversal: (id: string) => api.get<T.RefundTransferReversal>(`/v1/refunds/${enc(id)}/transfer_reversal`),
};

/** Unmasked personal data (customers:read_pii); every such read is audited. */
const pii = (on: boolean): Query | undefined => (on ? { 'expand[]': ['customer_pii'] } : undefined);

export interface PaymentPageItemInput {
  /** Updates only: the item to keep, with its sales. */
  id?: string;
  name: string;
  description?: string;
  amount_type?: 'fixed' | 'customer_choice';
  amount: number;
  min_amount?: number;
  max_amount?: number;
  required?: boolean;
  max_quantity?: number;
  stock?: number;
  /** The item's own split plan, in place of the page's. On an update an item sent without it keeps its plan; null ends it. */
  transfers?: T.TransferPlanItem[] | null;
}

/** PATCH /v1/payment_pages/{id}: absent fields are kept, an empty text clears one, and null clears expires_at. */
export interface PaymentPageUpdate {
  title?: string;
  description?: string;
  slug?: string;
  /** Replaces the whole list. */
  items?: PaymentPageItemInput[];
  customer_fields?: T.PaymentPageCustomerFields;
  /** Replaces the whole list. */
  fields?: T.PaymentPageField[];
  button_text?: string;
  success_message?: string;
  theme_color?: string;
  /** The page asks for a discount code. */
  allow_coupons?: boolean;
  allowed_methods?: string[];
  return_url?: string;
  expires_at?: string | null;
}

/** POST /v1/payment_pages. The currency never changes. */
export interface PaymentPageInput extends PaymentPageUpdate {
  title: string;
  currency: string;
  items: PaymentPageItemInput[];
}

/** Payment pages have the permissions of payment links. */
export const paymentPages = {
  list: (q: ListQuery & { status?: string } = {}) => list<T.PaymentPage>('/v1/payment_pages', q),
  get: (id: string) => api.get<T.PaymentPage>(`/v1/payment_pages/${enc(id)}`, { query: { 'expand[]': ['qr_code'] } }),
  create: (body: PaymentPageInput, key?: string) => api.post<T.PaymentPage>('/v1/payment_pages', body, k(key)),
  update: (id: string, body: PaymentPageUpdate, key?: string) => api.patch<T.PaymentPage>(`/v1/payment_pages/${enc(id)}`, body, k(key)),
  /** Replaces the split plan of the page's orders; null ends it. */
  setTransfers: (id: string, transfers: T.TransferPlanItem[] | null, key?: string) =>
    api.patch<T.PaymentPage>(`/v1/payment_pages/${enc(id)}`, { transfers }, k(key)),
  deactivate: (id: string, key?: string) => api.post<T.PaymentPage>(`/v1/payment_pages/${enc(id)}/deactivate`, {}, k(key)),
  activate: (id: string, key?: string) => api.post<T.PaymentPage>(`/v1/payment_pages/${enc(id)}/activate`, {}, k(key)),
  orders: (q: ListQuery & { payment_page_id?: string; status?: string }, showPii = false) =>
    list<T.PaymentPageOrder>('/v1/payment_page_orders', { ...q, ...pii(showPii) }),
  /** Puts items of a paid order back into stock; without lines, everything not back yet. */
  restock: (id: string, lines: { item_id: string; quantity: number }[] | undefined, key?: string) =>
    api.post<T.PaymentPageOrder>(`/v1/payment_page_orders/${enc(id)}/restock`, lines ? { lines } : {}, k(key)),
};

export interface BatchInput {
  type: T.BatchType;
  name?: string;
  rows: (PaymentLinkInput | T.BatchRefundRow)[];
}

/** Many payment links or refunds from one request: the permissions of what the batch makes. */
export const batches = {
  list: (q: ListQuery & { type?: string; status?: string } = {}) => list<T.Batch>('/v1/batches', q),
  get: (id: string) => api.get<T.Batch>(`/v1/batches/${enc(id)}`),
  rows: (id: string, q: ListQuery & { status?: string } = {}) => list<T.BatchRow>(`/v1/batches/${enc(id)}/rows`, q),
  create: (body: BatchInput, key?: string) => api.post<T.Batch>('/v1/batches', body, k(key)),
  cancel: (id: string, key?: string) => api.post<T.Batch>(`/v1/batches/${enc(id)}/cancel`, {}, k(key)),
};

export interface InvoiceFilters {
  payment_id?: string;
  customer_id?: string;
  invoice_id?: string;
  number?: string;
  kind?: string;
  status?: string;
  'created[gte]'?: string;
  'created[lt]'?: string;
}

/** Tax invoices and credit notes: payments:read to see, payments:write to create and to credit. */
export const invoices = {
  list: (q: InvoiceFilters & ListQuery) => list<T.Invoice>('/v1/invoices', q),
  get: (id: string, showPii = false) => api.get<T.Invoice>(`/v1/invoices/${enc(id)}`, { query: pii(showPii) }),
  /** Makes the invoice of a succeeded payment, or completes its draft. */
  create: (paymentId: string, body: T.InvoiceRequest, key?: string) =>
    api.post<T.Invoice>(`/v1/payments/${enc(paymentId)}/invoice`, body, k(key)),
  creditNote: (id: string, body: { amount: number; reason: string }, key?: string) =>
    api.post<T.Invoice>(`/v1/invoices/${enc(id)}/credit_notes`, body, k(key)),
};

// ---------------------------------------------------------------------------
// Customers, mandates, disputes, events
// ---------------------------------------------------------------------------
export interface CustomerUpdate {
  tax_id?: string;
  /** An empty address removes it. */
  address?: T.Address;
}

export const customers = {
  list: (q: ListQuery & { email?: string; reference?: string }) => list<T.Customer>('/v1/customers', q),
  get: (id: string, showPii = false) => api.get<T.Customer>(`/v1/customers/${enc(id)}`, { query: pii(showPii) }),
  update: (id: string, body: CustomerUpdate, key?: string) => api.patch<T.Customer>(`/v1/customers/${enc(id)}`, body, k(key)),
  paymentMethods: (id: string) => list<T.PaymentMethodToken>(`/v1/customers/${enc(id)}/payment_methods`),
  deletePaymentMethod: (id: string, pmtId: string, key?: string) =>
    api.delete<void>(`/v1/customers/${enc(id)}/payment_methods/${enc(pmtId)}`, k(key)),
  /** Queues an export of all the customer's personal data, in clear (downloaded from Data export). */
  exportData: (id: string, key?: string) => api.post<T.DataExport>(`/v1/customers/${enc(id)}/data_export`, {}, k(key)),
};

export interface CustomerPortalInput {
  customer: string;
  return_url?: string;
  /** Seconds the link works, 300 to 86400 (default 3600). */
  expires_in?: number;
  /** Let the customer change their name, e-mail, phone, tax number and billing address on the page. */
  allow_details_update?: boolean;
}

export const customerPortal = {
  /** A customer's portal links, newest first, without their secrets. */
  list: (q: { customer: string; status?: 'open' } & ListQuery) => list<T.CustomerPortalSession>('/v1/customer_portal/sessions', q),
  create: (body: CustomerPortalInput, key?: string) => api.post<T.CustomerPortalSession>('/v1/customer_portal/sessions', body, k(key)),
  expire: (id: string, key?: string) => api.post<T.CustomerPortalSession>(`/v1/customer_portal/sessions/${enc(id)}/expire`, {}, k(key)),
};

export interface MandateInput {
  customer_id: string;
  method: { type: string; apm?: { type: string } };
  amount_rule: string;
  max_amount: number;
  currency: string;
  frequency: string;
  end_at?: string;
}

export interface DebitInput {
  amount: number;
  order_id: string;
  description?: string;
}

export const mandates = {
  create: (body: MandateInput, key?: string) => api.post<T.Mandate>('/v1/mandates', body, k(key)),
  debit: (id: string, body: DebitInput, key?: string) => api.post<T.Payment>(`/v1/mandates/${enc(id)}/executions`, body, k(key)),
  list: (q: ListQuery & { customer_id?: string; status?: string }) => list<T.Mandate>('/v1/mandates', q),
  get: (id: string) => api.get<T.Mandate>(`/v1/mandates/${enc(id)}`),
  action: (id: string, action: 'pause' | 'resume' | 'revoke', key?: string) =>
    api.post<T.Mandate>(`/v1/mandates/${enc(id)}/${action}`, {}, k(key)),
};

export interface PlanInput {
  name: string;
  amount: number;
  currency: string;
  frequency: string;
  trial_days?: number;
}

export const plans = {
  list: (q: ListQuery & { active?: boolean }) => list<T.Plan>('/v1/plans', q),
  create: (body: PlanInput, key?: string) => api.post<T.Plan>('/v1/plans', body, k(key)),
  setActive: (id: string, active: boolean, key?: string) => api.patch<T.Plan>(`/v1/plans/${enc(id)}`, { active }, k(key)),
};

export interface CouponInput {
  name: string;
  code?: string;
  percent_off?: number;
  amount_off?: number;
  currency?: string;
  duration: 'once' | 'repeating' | 'forever';
  duration_periods?: number;
  max_redemptions?: number;
  redeem_by?: string;
  /** Default: subscriptions. payment_pages needs a code. */
  applies_to?: T.CouponUse[];
}

/** PATCH /v1/coupons/{id}: the discount itself never changes. */
export interface CouponUpdate {
  name?: string;
  applies_to?: T.CouponUse[];
}

export const coupons = {
  list: (q: ListQuery & { active?: boolean }) => list<T.Coupon>('/v1/coupons', q),
  get: (id: string) => api.get<T.Coupon>(`/v1/coupons/${enc(id)}`),
  create: (body: CouponInput, key?: string) => api.post<T.Coupon>('/v1/coupons', body, k(key)),
  setActive: (id: string, active: boolean, key?: string) => api.patch<T.Coupon>(`/v1/coupons/${enc(id)}`, { active }, k(key)),
  update: (id: string, body: CouponUpdate, key?: string) => api.patch<T.Coupon>(`/v1/coupons/${enc(id)}`, body, k(key)),
};

export interface SubscriptionInput {
  customer_id: string;
  plan_id: string;
  method: MandateInput['method'];
  total_cycles?: number;
  notify_customer?: boolean;
  /** The id or code of a coupon. */
  coupon?: string;
  /** Splits each payment once it is captured, by percent. */
  transfers?: T.TransferPlanItem[];
}

export const subscriptions = {
  list: (q: ListQuery & { customer_id?: string; status?: string }) => list<T.Subscription>('/v1/subscriptions', q),
  get: (id: string) => api.get<T.Subscription>(`/v1/subscriptions/${enc(id)}`),
  create: (body: SubscriptionInput, key?: string) => api.post<T.Subscription>('/v1/subscriptions', body, k(key)),
  action: (id: string, action: 'pause' | 'resume' | 'cancel' | 'bill_now', body: { at_period_end?: boolean } = {}, key?: string) =>
    api.post<T.Subscription>(`/v1/subscriptions/${enc(id)}/${action}`, body, k(key)),
  keep: (id: string, key?: string) => api.patch<T.Subscription>(`/v1/subscriptions/${enc(id)}`, { cancel_at_period_end: false }, k(key)),
  /** Moves the subscription to an existing mandate, or asks the customer to approve a new one (`method`). */
  changeMandate: (id: string, body: { mandate_id: string } | { method: MandateInput['method']; max_amount?: number }, key?: string) =>
    api.post<T.Subscription>(`/v1/subscriptions/${enc(id)}/mandate_change`, body, k(key)),
  cancelMandateChange: (id: string, key?: string) => api.post<T.Subscription>(`/v1/subscriptions/${enc(id)}/mandate_change/cancel`, {}, k(key)),
  /** Refunds the credit an ended subscription had left (all of it without `amount`) from its payments. */
  refundCredit: (id: string, body: { amount?: number } = {}, key?: string) =>
    api.post<T.SubscriptionCreditRefund>(`/v1/subscriptions/${enc(id)}/refund_credit`, body, k(key)),
  /** `next_payment` adds the price difference for the rest of the period to the next payment. */
  changePlan: (id: string, body: { plan_id: string; proration: 'none' | 'next_payment' }, key?: string) =>
    api.patch<T.Subscription>(`/v1/subscriptions/${enc(id)}`, body, k(key)),
  /** A coupon's id or code replaces the coupon from the next payment; null takes it away. */
  setCoupon: (id: string, coupon: string | null, key?: string) => api.patch<T.Subscription>(`/v1/subscriptions/${enc(id)}`, { coupon }, k(key)),
  /** Replaces the split plan from the next payment that starts; null ends it. */
  setTransfers: (id: string, transfers: T.TransferPlanItem[] | null, key?: string) =>
    api.patch<T.Subscription>(`/v1/subscriptions/${enc(id)}`, { transfers }, k(key)),
  previewChange: (id: string, planId: string) =>
    api.get<T.PlanChangePreview>(`/v1/subscriptions/${enc(id)}/plan_change_preview`, { query: { plan_id: planId } }),
  charges: (id: string, q: ListQuery) => list<T.SubscriptionCharge>(`/v1/subscriptions/${enc(id)}/charges`, q),
  chargeAction: (id: string, chargeId: string, action: 'retry' | 'void', key?: string) =>
    api.post<T.SubscriptionCharge>(`/v1/subscriptions/${enc(id)}/charges/${enc(chargeId)}/${action}`, {}, k(key)),
};

export const disputes = {
  list: (q: ListQuery & { status?: string; payment_id?: string }) => list<T.Dispute>('/v1/disputes', q),
  get: (id: string) => api.get<T.Dispute>(`/v1/disputes/${enc(id)}`),
  submitEvidence: (id: string, body: T.DisputeEvidenceRequest, key?: string) =>
    api.post<T.Dispute>(`/v1/disputes/${enc(id)}/evidence`, body, k(key)),
  defenseReasons: (id: string) => api.get<T.ListResponse<T.DisputeDefenseReason>>(`/v1/disputes/${enc(id)}/defense_reasons`),
  accept: (id: string, handledExternally: boolean, key?: string) =>
    api.post<T.Dispute>(`/v1/disputes/${enc(id)}/accept`, { handled_externally: handledExternally }, k(key)),
};

export const events = {
  list: (q: ListQuery & { type?: string; 'created[gte]'?: string; 'created[lt]'?: string }) =>
    list<T.PayMeshEvent>('/v1/events', q),
  get: (id: string) => api.get<T.PayMeshEvent>(`/v1/events/${enc(id)}`),
  redeliver: (id: string, endpointId: string, key?: string) =>
    api.post<T.WebhookDelivery>(`/v1/admin/events/${enc(id)}/redeliver`, { endpoint_id: endpointId }, k(key)),
};

// ---------------------------------------------------------------------------
// Providers
// ---------------------------------------------------------------------------
export const adapters = {
  list: () => api.get<T.ListResponse<T.AdapterManifest>>('/v1/admin/adapters'),
};

/** The go-live report: what the live environment and this server still need before real payments. */
export const goLive = {
  get: () => api.get<T.GoLiveReport>('/v1/admin/go_live'),
};

export const connections = {
  list: (q: ListQuery = {}) => list<T.Connection>('/v1/admin/connections', { limit: 100, ...q }),
  get: (id: string) => api.get<T.Connection>(`/v1/admin/connections/${enc(id)}`),
  create: (body: T.CreateConnectionRequest, key?: string) =>
    api.post<T.Connection>('/v1/admin/connections', body, k(key)),
  update: (id: string, body: Partial<T.CreateConnectionRequest>, key?: string) =>
    api.patch<T.Connection>(`/v1/admin/connections/${enc(id)}`, body, k(key)),
  validate: (id: string, key?: string) =>
    api.post<T.ValidationResult>(`/v1/admin/connections/${enc(id)}/validate`, {}, k(key)),
  rotateCredentials: (id: string, credentials: Record<string, string>, overlapHours: number, key?: string) =>
    api.post<T.Connection>(
      `/v1/admin/connections/${enc(id)}/rotate_credentials`,
      { credentials, overlap_hours: overlapHours },
      k(key),
    ),
  setEnabled: (id: string, enabled: boolean, key?: string, skipCheckReason?: string) =>
    api.post<T.Connection>(
      `/v1/admin/connections/${enc(id)}/${enabled ? 'enable' : 'disable'}`,
      enabled && skipCheckReason ? { skip_check: true, skip_check_reason: skipCheckReason } : {},
      k(key),
    ),
  health: (id: string) => api.get<T.ConnectionHealth>(`/v1/admin/connections/${enc(id)}/health`),
  verification: (id: string) => api.get<T.ConnectionVerification>(`/v1/admin/connections/${enc(id)}/verification`),
  testPayment: (id: string, body: { amount: number; currency: string }, key?: string) =>
    api.post<{ id: string; url: string }>(`/v1/admin/connections/${enc(id)}/test_payment`, body, k(key)),
  capabilities: (id: string) => api.get<T.ConnectionCapabilities>(`/v1/admin/connections/${enc(id)}/capabilities`),
  overrideHealth: (
    id: string,
    method: string,
    state: 'forced_open' | 'forced_closed' | 'auto',
    key?: string,
  ) => api.post<T.ConnectionHealth>(`/v1/admin/connections/${enc(id)}/health/override`, { method, state }, k(key)),
};

// ---------------------------------------------------------------------------
// Routing & risk
// ---------------------------------------------------------------------------
export const routing = {
  list: (q: ListQuery = {}) => list<T.RoutingPolicy>('/v1/admin/routing_policies', q),
  get: (id: string) => api.get<T.RoutingPolicy>(`/v1/admin/routing_policies/${enc(id)}`),
  create: (doc: T.PolicyDocument, key?: string) =>
    api.post<T.RoutingPolicy>('/v1/admin/routing_policies', doc, k(key)),
  /** draftVersion is the draft the change is based on; the server refuses it with 409 when there is a newer one. */
  saveDraft: (id: string, doc: T.PolicyDocument, draftVersion?: number, key?: string) =>
    api.put<T.RoutingPolicy>(`/v1/admin/routing_policies/${enc(id)}`, { ...doc, draft_version: draftVersion }, k(key)),
  validate: (id: string, doc?: T.PolicyDocument, key?: string) =>
    api.post<T.ValidationResult>(`/v1/admin/routing_policies/${enc(id)}/validate`, doc ?? {}, k(key)),
  activate: (id: string, document: T.PolicyDocument, draftVersion?: number, key?: string) =>
    api.post<T.RoutingPolicy>(`/v1/admin/routing_policies/${enc(id)}/activate`, { document, draft_version: draftVersion }, k(key)),
  rollback: (id: string, version: number, key?: string) =>
    api.post<T.RoutingPolicy>(`/v1/admin/routing_policies/${enc(id)}/rollback`, { version }, k(key)),
  versions: (id: string) =>
    api.get<T.ListResponse<T.PolicyVersion>>(`/v1/admin/routing_policies/${enc(id)}/versions`),
  simulate: (body: T.SimulationRequest, key?: string) =>
    api.post<T.RoutingDecision>('/v1/admin/routing/simulate', body, k(key)),
  decisions: (paymentId: string) =>
    api.get<T.ListResponse<T.RoutingDecision>>('/v1/admin/routing/decisions', { query: { payment_id: paymentId } }),
  decision: (id: string) => api.get<T.RoutingDecision>(`/v1/admin/routing/decisions/${enc(id)}`),
  replay: (id: string, key?: string) =>
    api.post<T.RoutingDecision>(`/v1/admin/routing/decisions/${enc(id)}/replay`, {}, k(key)),
};

export const risk = {
  getRules: () => api.get<T.RiskRules>('/v1/admin/risk_rules'),
  putRules: (rules: T.RiskRules, key?: string) => api.put<T.RiskRules>('/v1/admin/risk_rules', rules, k(key)),
  simulate: (body: { payment: T.SimulationPayment; rules?: T.RiskRules }, key?: string) =>
    api.post<T.RiskSimulationResult>('/v1/admin/risk/simulate', body, k(key)),
  listEntries: (list: T.BlocklistName, q: ListQuery = {}) =>
    api.get<T.ListResponse<T.BlocklistEntry>>(`/v1/admin/blocklists/${enc(list)}/entries`, { query: q }),
  addEntry: (list: T.BlocklistName, body: { value: string; note?: string }, key?: string) =>
    api.post<T.BlocklistEntry>(`/v1/admin/blocklists/${enc(list)}/entries`, body, k(key)),
  deleteEntry: (list: T.BlocklistName, entryId: string, key?: string) =>
    api.delete<void>(`/v1/admin/blocklists/${enc(list)}/entries/${enc(entryId)}`, k(key)),
};

// ---------------------------------------------------------------------------
// Webhooks
// ---------------------------------------------------------------------------
export interface WebhookEndpointInput {
  url: string;
  events: string[];
  api_version?: string;
  description?: string;
}

export interface AlertChannelInput {
  type: string;
  name: string;
  email?: string;
  url?: string;
  alerts: string[];
}

export const alerts = {
  list: (q: ListQuery & { status?: string } = {}) => list<T.Alert>('/v1/admin/alerts', q),
  channels: () => list<T.AlertChannel>('/v1/admin/alert_channels', { limit: 100 }),
  createChannel: (body: AlertChannelInput, key?: string) => api.post<T.AlertChannel>('/v1/admin/alert_channels', body, k(key)),
  updateChannel: (id: string, body: { name?: string; alerts?: string[]; status?: string }, key?: string) =>
    api.patch<T.AlertChannel>(`/v1/admin/alert_channels/${enc(id)}`, body, k(key)),
  removeChannel: (id: string, key?: string) => api.delete<T.AlertChannel>(`/v1/admin/alert_channels/${enc(id)}`, k(key)),
  testChannel: (id: string, key?: string) => api.post<T.AlertChannelTest>(`/v1/admin/alert_channels/${enc(id)}/test`, {}, k(key)),
};

export interface MessageEndpointInput {
  url: string;
  channel: 'sms' | 'whatsapp';
  kinds: string[];
}

export const messages = {
  endpoints: () => list<T.MessageEndpoint>('/v1/admin/message_endpoints'),
  createEndpoint: (body: MessageEndpointInput, key?: string) => api.post<T.MessageEndpoint>('/v1/admin/message_endpoints', body, k(key)),
  updateEndpoint: (id: string, body: { kinds?: string[]; status?: 'active' | 'paused' }, key?: string) =>
    api.patch<T.MessageEndpoint>(`/v1/admin/message_endpoints/${enc(id)}`, body, k(key)),
  removeEndpoint: (id: string, key?: string) => api.delete<T.MessageEndpoint>(`/v1/admin/message_endpoints/${enc(id)}`, k(key)),
  testEndpoint: (id: string, to: string, key?: string) => api.post<T.MessageEndpointTest>(`/v1/admin/message_endpoints/${enc(id)}/test`, { to }, k(key)),
  list: (q: ListQuery & { status?: string; object_id?: string } = {}) => list<T.CustomerMessage>('/v1/admin/customer_messages', q),
};

export const webhooks = {
  list: (q: ListQuery = {}) => list<T.WebhookEndpoint>('/v1/admin/webhook_endpoints', q),
  get: (id: string) => api.get<T.WebhookEndpoint>(`/v1/admin/webhook_endpoints/${enc(id)}`),
  create: (body: WebhookEndpointInput, key?: string) =>
    api.post<T.WebhookEndpoint>('/v1/admin/webhook_endpoints', body, k(key)),
  update: (id: string, body: Partial<WebhookEndpointInput>, key?: string) =>
    api.patch<T.WebhookEndpoint>(`/v1/admin/webhook_endpoints/${enc(id)}`, body, k(key)),
  remove: (id: string, key?: string) => api.delete<void>(`/v1/admin/webhook_endpoints/${enc(id)}`, k(key)),
  rotateSecret: (id: string, overlapHours: number, key?: string) =>
    api.post<T.WebhookEndpoint>(
      `/v1/admin/webhook_endpoints/${enc(id)}/rotate_secret`,
      { overlap_hours: overlapHours },
      k(key),
    ),
  test: (id: string, eventType: string, key?: string) =>
    api.post<T.WebhookDelivery>(`/v1/admin/webhook_endpoints/${enc(id)}/test`, { event_type: eventType }, k(key)),
  setPaused: (id: string, paused: boolean, key?: string) =>
    api.post<T.WebhookEndpoint>(`/v1/admin/webhook_endpoints/${enc(id)}/${paused ? 'pause' : 'resume'}`, {}, k(key)),
  deliveries: (id: string, q: ListQuery & { status?: string } = {}) =>
    list<T.WebhookDelivery>(`/v1/admin/webhook_endpoints/${enc(id)}/deliveries`, q),
};

// ---------------------------------------------------------------------------
// Files, reconciliation
// ---------------------------------------------------------------------------
export const files = {
  upload: (file: File, purpose: string, key?: string) => {
    const fd = new FormData();
    fd.append('file', file);
    fd.append('purpose', purpose);
    return api.post<T.FileObject>('/v1/admin/files', undefined, { formData: fd, ...k(key) });
  },
};

export interface CreateReconRunInput {
  connection_id: string;
  source: 'provider_api' | 'file';
  period_start: string;
  period_end: string;
  file_id?: string;
}

export const settlements = {
  list: (q: ListQuery & { connection_id?: string; state?: string; bank_status?: string } = {}) => list<T.Settlement>('/v1/admin/settlements', q),
  summary: () => api.get<{ rows: T.SettlementSummaryRow[] }>('/v1/admin/settlements/summary'),
  get: (id: string) => api.get<T.Settlement>(`/v1/admin/settlements/${enc(id)}`),
  transactions: (id: string, q: ListQuery = {}) => list<T.SettlementTransaction>(`/v1/admin/settlements/${enc(id)}/transactions`, q),
  bankCheck: (id: string, body: { status: string; note?: string }, key?: string) =>
    api.post<T.Settlement>(`/v1/admin/settlements/${enc(id)}/bank_check`, body, k(key)),
};

export const reconciliation = {
  runs: (q: ListQuery & { connection_id?: string; status?: string } = {}) =>
    list<T.ReconciliationRun>('/v1/admin/reconciliation/runs', q),
  run: (id: string) => api.get<T.ReconciliationRun>(`/v1/admin/reconciliation/runs/${enc(id)}`),
  createRun: (body: CreateReconRunInput, key?: string) =>
    api.post<T.ReconciliationRun>('/v1/admin/reconciliation/runs', body, k(key)),
  items: (runId: string, q: ListQuery & { outcome?: string } = {}) =>
    list<T.ReconciliationItem>(`/v1/admin/reconciliation/runs/${enc(runId)}/items`, q),
  resolve: (itemId: string, body: { resolution: T.ReconResolution; note: string; attempt_id?: string }, key?: string) =>
    api.post<T.ReconciliationItem>(`/v1/admin/reconciliation/items/${enc(itemId)}/resolve`, body, k(key)),
  feeAudit: (q: { connection_id?: string; from?: string; to?: string }) =>
    api.get<T.FeeAuditReport>('/v1/admin/reconciliation/fee_audit', { query: q }),
};

// ---------------------------------------------------------------------------
// Analytics
// ---------------------------------------------------------------------------
export const analytics = {
  overview: () => api.get<T.Overview>('/v1/admin/analytics/overview'),
  summary: (q: { from?: string; to?: string; group_by?: string }) =>
    api.get<T.AnalyticsSummary>('/v1/admin/analytics/summary', { query: q }),
  timeseries: (q: { metric: string; interval: string; connection_id?: string; from?: string; to?: string }) =>
    api.get<T.Timeseries>('/v1/admin/analytics/timeseries', { query: q }),
  /** MRR now and its movements per period, in one currency (default: the account's). */
  subscriptions: (q: { interval?: T.SubscriptionMetricsInterval; currency?: string; from?: string; to?: string } = {}) =>
    api.get<T.SubscriptionMetrics>('/v1/admin/analytics/subscriptions', { query: q }),
  /** Every change of a subscription's MRR, newest first. */
  mrrMovements: (q: ListQuery & { currency?: string; kind?: T.MrrMovementKind; subscription_id?: string; from?: string; to?: string } = {}) =>
    list<T.MrrMovement>('/v1/admin/analytics/subscriptions/movements', q),
  /** Gross and net volume, rates and paying customers of a range against the one before, per period. */
  revenue: (q: { from?: string; to?: string; interval?: T.AnalyticsInterval; currency?: string } = {}) =>
    api.get<T.AnalyticsRevenue>('/v1/admin/analytics/revenue', { query: q }),
  /** Payments split by a dimension (method, source, card network, failure reason, hour…). */
  breakdown: (q: { dimension: T.AnalyticsBreakdownDimension; from?: string; to?: string; currency?: string; limit?: number }) =>
    api.get<T.AnalyticsBreakdown>('/v1/admin/analytics/breakdown', { query: q }),
  /** Paying, new and returning customers, lifetime value and the top customers. */
  customers: (q: { from?: string; to?: string; currency?: string; limit?: number } = {}) =>
    api.get<T.AnalyticsCustomers>('/v1/admin/analytics/customers', { query: q }),
  /** Checkout, payment and payment link conversion (counts of every currency). */
  funnel: (q: { from?: string; to?: string } = {}) => api.get<T.AnalyticsFunnel>('/v1/admin/analytics/funnel', { query: q }),
};

// ---------------------------------------------------------------------------
// Developers & settings
// ---------------------------------------------------------------------------
export const apiKeys = {
  list: (q: ListQuery = {}) => list<T.ApiKey>('/v1/admin/api_keys', q),
  create: (body: T.CreateApiKeyRequest, key?: string) => api.post<T.ApiKey>('/v1/admin/api_keys', body, k(key)),
  update: (id: string, body: T.UpdateApiKeyRequest, key?: string) => api.patch<T.ApiKey>(`/v1/admin/api_keys/${enc(id)}`, body, k(key)),
  roll: (id: string, overlapHours: number, key?: string) =>
    api.post<T.ApiKey>(`/v1/admin/api_keys/${enc(id)}/roll`, { overlap_hours: overlapHours }, k(key)),
  revoke: (id: string, key?: string) => api.delete<T.ApiKey>(`/v1/admin/api_keys/${enc(id)}`, k(key)),
};

export const requestLogs = {
  list: (q: ListQuery & { status?: string; method?: string; path?: string; request_id?: string }) =>
    list<T.RequestLog>('/v1/admin/request_logs', q),
};

export const sandbox = {
  clock: () => api.get<T.SandboxClock>('/v1/admin/sandbox/clock'),
  advance: (duration: string, key?: string) =>
    api.post<T.SandboxClock>('/v1/admin/sandbox/clock/advance', { duration }, k(key)),
};

export const users = {
  list: (q: ListQuery = {}) => list<T.User>('/v1/admin/users', q),
  invite: (body: { email: string; role: string }, key?: string) => api.post<T.User>('/v1/admin/users', body, k(key)),
  changeRole: (id: string, role: string, key?: string) =>
    api.patch<T.User>(`/v1/admin/users/${enc(id)}`, { role }, k(key)),
  setRefundLimit: (id: string, refundLimit: number, key?: string) =>
    api.patch<T.User>(`/v1/admin/users/${enc(id)}`, { refund_limit: refundLimit }, k(key)),
  remove: (id: string, key?: string) => api.delete<void>(`/v1/admin/users/${enc(id)}`, k(key)),
};

export const tenant = {
  get: () => api.get<T.Tenant>('/v1/admin/tenant'),
  update: (body: Partial<Pick<T.Tenant, 'name' | 'country' | 'default_currency' | 'timezone' | 'api_version' | 'settings'>>, key?: string) =>
    api.patch<T.Tenant>('/v1/admin/tenant', body, k(key)),
};

export const audit = {
  list: (q: ListQuery & { actor?: string; action?: string; from?: string; to?: string }) =>
    list<T.AuditEvent>('/v1/admin/audit_events', q),
  verify: (key?: string) => api.post<T.AuditVerifyResult>('/v1/admin/audit/verify', {}, k(key)),
};

export const exportsApi = {
  list: (q: ListQuery = {}) => list<T.DataExport>('/v1/admin/exports', q),
  create: (body: { objects: string[]; from: string; to: string; format: 'csv' | 'jsonl' }, key?: string) =>
    api.post<T.DataExport>('/v1/admin/exports', body, k(key)),
  get: (id: string) => api.get<T.DataExport>(`/v1/admin/exports/${enc(id)}`),
  downloadUrl: (id: string) => `/v1/admin/exports/${enc(id)}/download`,
  download: (id: string) => api.get<Response>(`/v1/admin/exports/${enc(id)}/download`, { raw: true }),
};

/** Reports e-mailed on a schedule. Reading needs analytics:read; the rest exports:write. */
export const reportSchedules = {
  list: (q: ListQuery = {}) => list<T.ReportSchedule>('/v1/admin/report_schedules', q),
  get: (id: string) => api.get<T.ReportSchedule>(`/v1/admin/report_schedules/${enc(id)}`),
  create: (body: T.ReportScheduleCreateRequest, key?: string) => api.post<T.ReportSchedule>('/v1/admin/report_schedules', body, k(key)),
  update: (id: string, body: T.ReportScheduleUpdateRequest, key?: string) =>
    api.patch<T.ReportSchedule>(`/v1/admin/report_schedules/${enc(id)}`, body, k(key)),
  remove: (id: string) => api.delete<{ id: string; deleted: boolean }>(`/v1/admin/report_schedules/${enc(id)}`),
  /** Sends the report of the last complete period now. At most 10 an hour for each account (429). */
  send: (id: string, key?: string) => api.post<T.ReportRun>(`/v1/admin/report_schedules/${enc(id)}/send`, {}, k(key)),
  runs: (id: string, q: ListQuery = {}) => list<T.ReportRun>(`/v1/admin/report_schedules/${enc(id)}/runs`, q),
  /** The active members who may receive a kind of report (one list, sorted by e-mail). Needs exports:write. */
  recipients: (kind: T.ReportKind) => list<T.ReportRecipient>('/v1/admin/report_recipients', { kind }),
};

export const license = {
  get: () => api.get<T.License>('/v1/admin/license'),
};

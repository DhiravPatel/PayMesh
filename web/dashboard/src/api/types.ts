/**
 * TypeScript shapes for every PayMesh object the dashboard consumes.
 * Source: docs/dev/IMPLEMENTATION_NOTES.md §6 and specification chapters 04, 06, 07, 08.
 *
 * Enums are typed as `Known | (string & {})` because the API contract says clients MUST
 * handle unknown enum values gracefully (04 §4.1).
 */

/** Allows known literals while still accepting future values. */
export type Open<T extends string> = T | (string & {});

export type Environment = 'test' | 'live';
export type Id = string;
export type Timestamp = string; // RFC 3339 UTC with milliseconds
export type Metadata = Record<string, string>;

// ---------------------------------------------------------------------------
// Envelopes
// ---------------------------------------------------------------------------

export interface ListResponse<T> {
  object: 'list';
  data: T[];
  has_more: boolean;
  next_cursor: string | null;
}

export interface ProviderErrorInfo {
  code: string;
  connection_id?: string;
  provider_code?: string;
  raw_code?: string;
}

export interface ApiErrorBody {
  type: Open<
    | 'invalid_request_error'
    | 'authentication_error'
    | 'permission_error'
    | 'rate_limit_error'
    | 'payment_error'
    | 'provider_error'
    | 'api_error'
  >;
  code: string;
  message: string;
  param?: string | null;
  request_id?: string;
  retryable?: boolean;
  doc_url?: string;
  provider?: ProviderErrorInfo | null;
  details?: Record<string, unknown>;
}

export interface ErrorEnvelope {
  error: ApiErrorBody;
}

// ---------------------------------------------------------------------------
// Auth
// ---------------------------------------------------------------------------

export type Role = Open<'owner' | 'admin' | 'developer' | 'finance' | 'support' | 'read_only' | 'auditor'>;

export interface SessionUser {
  id: Id;
  email: string;
  name?: string;
  /** The account has a second factor (authenticator app or security key). */
  mfa_enabled: boolean;
  /** The authenticator app (TOTP) is on. */
  totp_enabled?: boolean;
}

export interface Membership {
  tenant_id: Id;
  tenant_name: string;
  role: Role;
}

/** Tenant setting settings.require_mfa: which members must use two-step verification. */
export type RequireMfa = Open<'off' | 'admins' | 'all'>;

export interface SessionResponse {
  user: SessionUser;
  memberships: Membership[];
  csrf_token: string;
  tenant_id?: Id;
  environment?: Environment;
  role?: Role;
  /** The session was confirmed with a second factor (at sign-in or by re-authentication). */
  mfa_verified?: boolean;
  /** Gate: the user must choose a new password before anything else (e.g. the generated owner password). */
  password_change_required?: boolean;
  /** Gate: the session's account requires two-step verification for this member and the session is not verified. */
  mfa_enrollment_required?: boolean;
  tenant_require_mfa?: RequireMfa;
}

/** A second factor kind listed in error.details.mfa_methods of 401 mfa_required. */
export type MfaMethod = Open<'totp' | 'webauthn' | 'recovery_code'>;

// WebAuthn JSON shapes (WebAuthn Level 3 *JSON types): every binary value is base64url without padding.
export interface WebAuthnCredentialDescriptorJSON {
  type: string;
  id: string;
  transports?: string[];
}

/** PublicKeyCredentialRequestOptionsJSON, as sent in error.details.webauthn. */
export interface WebAuthnRequestOptionsJSON {
  challenge: string;
  rpId?: string;
  timeout?: number;
  userVerification?: string;
  allowCredentials?: WebAuthnCredentialDescriptorJSON[];
}

/** PublicKeyCredentialCreationOptionsJSON (POST /v1/auth/webauthn/register/options → publicKey). */
export interface WebAuthnCreationOptionsJSON {
  challenge: string;
  rp: { id?: string; name: string };
  user: { id: string; name: string; displayName: string };
  pubKeyCredParams: { type: string; alg: number }[];
  timeout?: number;
  excludeCredentials?: WebAuthnCredentialDescriptorJSON[];
  authenticatorSelection?: { authenticatorAttachment?: string; residentKey?: string; requireResidentKey?: boolean; userVerification?: string };
  attestation?: string;
  /** Client extension inputs; the dashboard adds credProps when it creates a passkey. */
  extensions?: Record<string, unknown>;
}

/** A new credential (navigator.credentials.create), serialised for POST /v1/auth/webauthn/register. */
export interface WebAuthnRegistrationJSON {
  id: string;
  rawId: string;
  type: string;
  response: { clientDataJSON: string; attestationObject: string; transports?: string[] };
  authenticatorAttachment?: string;
  clientExtensionResults: Record<string, unknown>;
}

/** An assertion (navigator.credentials.get), sent as the `webauthn` second factor. */
export interface WebAuthnAssertionJSON {
  id: string;
  rawId: string;
  type: string;
  response: { clientDataJSON: string; authenticatorData: string; signature: string; userHandle?: string };
  authenticatorAttachment?: string;
  clientExtensionResults: Record<string, unknown>;
}

/** error.details of 401 mfa_required. */
export interface MfaRequiredDetails {
  mfa_methods?: MfaMethod[];
  webauthn?: WebAuthnRequestOptionsJSON;
}

/** Exactly one of these accompanies a request that needs a second factor. */
export interface SecondFactor {
  totp_code?: string;
  recovery_code?: string;
  webauthn?: WebAuthnAssertionJSON;
}

export interface LoginRequest extends SecondFactor {
  email: string;
  password: string;
}

export interface ReauthRequest extends SecondFactor {
  password: string;
}

export interface AcceptInvitationRequest extends SecondFactor {
  token: string;
  password: string;
}

export interface ResetPasswordRequest extends SecondFactor {
  token: string;
  password: string;
}

export interface ReauthResponse {
  reauthenticated_at: Timestamp;
}

export interface MfaSetupResponse {
  secret: string;
  otpauth_url: string;
}

/** POST /v1/auth/mfa/enable: recovery codes when this enrolment created the account's first ones. */
export interface MfaEnableResponse {
  recovery_codes?: string[];
}

export interface RecoveryCodesResponse {
  recovery_codes: string[];
}

export interface SecurityKey {
  id: Id;
  object: 'security_key';
  name: string;
  created_at: Timestamp;
  last_used_at: Timestamp | null;
  /** The credential is synced (a passkey backed up by its provider). */
  backed_up: boolean;
  transports: string[];
  /** Added as a passkey: it also signs in without a password (POST /v1/auth/passkey/login). */
  passkey?: boolean;
}

/** GET /v1/auth/mfa */
export interface MfaStatus {
  object: 'mfa_status';
  totp_enabled: boolean;
  recovery_codes_remaining: number;
  /** The server has a WebAuthn relying party id (security keys can be used). */
  webauthn_available: boolean;
  security_keys: SecurityKey[];
}

export interface WebAuthnRegisterOptionsResponse {
  publicKey: WebAuthnCreationOptionsJSON;
}

export interface WebAuthnRegisterRequest {
  name: string;
  credential: WebAuthnRegistrationJSON;
  /** The credential was created with the passkey options (POST /v1/auth/webauthn/register/options with passkey: true). */
  passkey: boolean;
}

/** POST /v1/auth/passkey/options: the options of navigator.credentials.get for a passkey sign-in. */
export interface PasskeyOptionsResponse {
  publicKey: WebAuthnRequestOptionsJSON;
}

/** POST /v1/auth/passkey/login */
export interface PasskeyLoginRequest {
  credential: WebAuthnAssertionJSON;
}

export interface WebAuthnRegisterResponse {
  security_key: SecurityKey;
  recovery_codes?: string[];
}

/** One of the signed-in user's own sessions (GET /v1/auth/sessions). */
export interface DashboardSession {
  id: string;
  object: 'dashboard_session';
  created_at: string;
  last_seen_at: string;
  expires_at: string;
  ip?: string;
  user_agent?: string;
  current: boolean;
}

// ---------------------------------------------------------------------------
// Payments
// ---------------------------------------------------------------------------

export type PaymentStatus = Open<
  | 'created'
  | 'requires_review'
  | 'requires_customer_action'
  | 'processing'
  | 'authorized'
  | 'succeeded'
  | 'failed'
  | 'cancelled'
  | 'expired'
>;

export type AttemptStatus = Open<
  | 'initialized'
  | 'request_sent'
  | 'requires_action'
  | 'processing'
  | 'authorized'
  | 'succeeded'
  | 'failed'
  | 'cancelled'
  | 'expired'
  | 'unknown'
>;

export type PaymentMethodType = Open<
  'upi' | 'card' | 'netbanking' | 'wallet' | 'emi' | 'bnpl' | 'bank_transfer'
>;

export interface PaymentMethod {
  type: PaymentMethodType;
  upi?: { flow?: Open<'intent' | 'qr' | 'collect'>; vpa?: string; payer_vpa_masked?: string };
  card?: {
    token?: string;
    network_preference?: string;
    installments?: number | null;
    provider_hosted?: boolean;
    brand?: string;
    last4?: string;
    /** BIN metadata; used by routing simulation (see report). */
    network?: string;
    issuer_country?: string;
    type?: string;
    bin?: string;
  };
  netbanking?: { bank_code?: string };
  wallet?: { provider?: string };
  emi?: { kind?: string; tenure_months?: number; bank_code?: string };
  bnpl?: { provider?: string };
  bank_transfer?: { kind?: string };
  /** Provider-reported, masked method details. */
  details?: {
    card?: { brand?: string; last4?: string };
    /** A credit to a virtual account. The payer's name and full account number are not kept. */
    bank_transfer?: { mode?: Open<BankTransferMode>; payer_account_last4?: string; payer_ifsc?: string };
    /** Same as bank_transfer.mode. */
    transfer_mode?: string;
    /** Same as bank_transfer.payer_account_last4. */
    payer_account_last4?: string;
    /** Same as bank_transfer.payer_ifsc. */
    payer_ifsc?: string;
    [key: string]: unknown;
  };
}

export interface NextAction {
  type: string;
  [key: string]: unknown;
}

export interface PaymentAttempt {
  id: Id;
  object: 'payment_attempt';
  sequence: number;
  provider: string;
  connection_id: Id;
  status: AttemptStatus;
  reached_provider: Open<'yes' | 'no' | 'maybe'>;
  reached_customer: boolean | Open<'yes' | 'no'>;
  failure_code?: string;
  failure_category?: string;
  failover_reason?: string;
  /** PayMesh asked the provider to run 3-D Secure on this attempt. */
  three_ds_requested?: boolean;
  /** Same-connection re-attempt that is not a failover (`authentication_required`). */
  reattempt_reason?: string;
  provider_payment_id?: string;
  provider_order_id?: string;
  provider_reference: string;
  rrn?: string;
  utr?: string;
  arn?: string;
  created_at: Timestamp;
  request_sent_at?: Timestamp;
  completed_at?: Timestamp;
  duplicate_capture?: boolean;
  duplicate_provider_payment_ids?: string[];
}

export type RefundStatus = Open<'pending' | 'processing' | 'succeeded' | 'failed' | 'unknown' | 'cancelled'>;
export type RefundReason = Open<'requested_by_customer' | 'duplicate' | 'fraudulent' | 'order_cancelled' | 'other'>;

/** The answer of `POST /v1/subscriptions/{id}/refund_credit`. */
export interface SubscriptionCreditRefund {
  object: 'subscription_credit_refund';
  subscription_id: Id;
  amount: number;
  currency: string;
  refunds: Refund[];
  refundable_credit: number;
}

export interface Refund {
  id: Id;
  object: 'refund';
  payment_id: Id;
  amount: number;
  currency: string;
  status: RefundStatus;
  provider: string;
  provider_refund_id?: string;
  provider_payment_id?: string;
  speed_requested?: Open<'normal' | 'instant'>;
  speed_processed?: Open<'normal' | 'instant'>;
  arn?: string | null;
  rrn?: string;
  utr?: string;
  reason?: RefundReason;
  refund_reference?: string;
  failure_code?: string;
  origin: Open<'merchant' | 'provider_auto' | 'duplicate_auto'>;
  metadata: Metadata;
  created_at: Timestamp;
  updated_at: Timestamp;
  livemode: boolean;
}

export interface Payment {
  id: Id;
  object: 'payment';
  order_id: string;
  amount: number;
  currency: string;
  status: PaymentStatus;
  outcome_uncertain: boolean;
  payment_method?: PaymentMethod;
  capture_method: Open<'automatic' | 'manual'>;
  provider?: string;
  connection_id?: Id;
  next_action?: NextAction;
  receipt_url?: string;
  checkout_url?: string;
  amount_captured: number;
  amount_capturable: number;
  amount_refunded: number;
  amount_refund_pending: number;
  refund_status: Open<'none' | 'partial' | 'full'>;
  late_success: boolean;
  capture_failed?: boolean;
  duplicate_detected?: boolean;
  failure_code?: string;
  failure_message?: string;
  customer_id?: Id;
  mandate_id?: Id;
  checkout_session_id?: Id;
  /** The UPI QR code the customer paid with; the customer started the payment. */
  qr_code_id?: Id;
  /** The virtual account the customer paid into (bank transfer or UPI); the customer started the payment. */
  virtual_account_id?: Id;
  description?: string;
  return_url?: string;
  expires_at?: Timestamp;
  created_at: Timestamp;
  updated_at: Timestamp;
  livemode: boolean;
  metadata: Metadata;
  simulated?: boolean;
  attempts?: PaymentAttempt[];
  refunds?: Refund[];
}

export interface PaymentListFilters {
  status?: string;
  order_id?: string;
  customer_id?: string;
  /** Not in 04 §4.3.4 — requested from backend (mandate executions list). */
  mandate_id?: string;
  payment_link_id?: string;
  /** Payments made with this UPI QR code. */
  qr_code_id?: string;
  /** Credits to this virtual account. */
  virtual_account_id?: string;
  provider?: string;
  connection_id?: string;
  payment_method_type?: string;
  currency?: string;
  'created[gte]'?: string;
  'created[lt]'?: string;
  'amount[gte]'?: string;
  'amount[lte]'?: string;
  outcome_uncertain?: string;
}

export type TimelineKind = Open<
  | 'routing'
  | 'attempt'
  | 'observation'
  | 'failover'
  | 'inquiry'
  | 'event'
  | 'webhook_delivery'
  | 'inbound_webhook'
  | 'refund'
>;

export interface TimelineEntry {
  at: Timestamp;
  kind: TimelineKind;
  attempt_id?: Id;
  message: string;
  details: Record<string, unknown>;
}

export interface Timeline {
  payment_id: Id;
  entries: TimelineEntry[];
}

export interface CreateRefundRequest {
  provider_payment_id?: string;
  amount?: number;
  reason?: RefundReason;
  speed?: 'normal' | 'instant';
  refund_reference?: string;
  metadata?: Metadata;
  /**
   * Take the payment's transfers back in proportion to the refund once it succeeds. Needs payments:write
   * too, and a payment with transfers left to reverse; not for a duplicate charge.
   */
  reverse_transfers?: boolean;
}

// ---------------------------------------------------------------------------
// Checkout sessions
// ---------------------------------------------------------------------------

export interface CheckoutSession {
  id: Id;
  object: 'checkout_session';
  status: Open<'open' | 'complete' | 'expired' | 'cancelled'>;
  amount: number;
  currency: string;
  order_id: string;
  allowed_methods: string[];
  method_order: string[];
  url: string;
  client_secret?: string;
  payment_id?: Id;
  return_url: string;
  ui: Record<string, unknown>;
  expires_at: Timestamp;
  created_at: Timestamp;
  livemode: boolean;
  /** The split plan its payment is made with. */
  transfers?: TransferPlanItem[];
}

// ---------------------------------------------------------------------------
// Customers, saved methods, mandates
// ---------------------------------------------------------------------------

export interface Customer {
  id: Id;
  object: 'customer';
  reference?: string;
  name?: string;
  email?: string;
  phone?: string;
  /** For invoices; masked like the other details unless expand[]=customer_pii. */
  tax_id?: string;
  address?: Address;
  metadata: Metadata;
  anonymised: boolean;
  created_at: Timestamp;
  livemode?: boolean;
}

/** A link to one customer's portal (POST /v1/customer_portal/sessions). */
export interface CustomerPortalSession {
  id: Id;
  object: 'customer_portal_session';
  customer_id: Id;
  /** The link with its secret; only in the answer that created the session. */
  url?: string;
  return_url?: string;
  expires_at: Timestamp;
  revoked_at: Timestamp | null;
  /** open while the link works; expired after expires_at; revoked once expired early. */
  status?: 'open' | 'expired' | 'revoked';
  /** The customer may change their name, e-mail, phone, tax number and billing address on the page. */
  allow_details_update?: boolean;
  /** When the customer last opened the link. */
  last_used_at?: Timestamp | null;
  livemode: boolean;
  created_at: Timestamp;
}

export interface Address {
  line1?: string;
  line2?: string;
  city?: string;
  state?: string;
  postal_code?: string;
  /** ISO 3166 code, such as IN. */
  country?: string;
}

// ---------------------------------------------------------------------------
// Tax invoices and credit notes (internal/invoices). Amounts include tax.
// ---------------------------------------------------------------------------

export interface InvoiceParty {
  name?: string;
  tax_id?: string;
  address?: Address;
}

export interface InvoiceLine {
  description: string;
  code?: string;
  quantity: number;
  unit?: string;
  /** Tax included. */
  amount: number;
  /** Basis points: 1800 is 18%. */
  tax_rate: number;
  taxable_amount: number;
  tax_amount: number;
}

export interface TaxPart {
  name: string;
  /** Percent, such as "9" or "2.5". */
  rate: string;
  amount: number;
}

export type DraftReason = Open<'buyer_state_unknown' | 'buyer_details_required' | 'buyer_tax_id_invalid'>;

export interface Invoice {
  id: Id;
  object: 'invoice';
  kind: Open<'invoice' | 'credit_note'>;
  status: Open<'draft' | 'issued'>;
  draft_reason?: DraftReason;
  number?: string;
  /** Tax invoice, Bill of supply, Invoice or Credit note. */
  title?: string;
  issued_at?: Timestamp;
  /** YYYY-MM-DD in the account's time zone. */
  issue_date?: string;
  payment_id: Id;
  order_id?: string;
  customer_id?: Id;
  /** The invoice a credit note belongs to. */
  invoice_id?: Id;
  refund_id?: Id;
  currency: string;
  amount: number;
  taxable_amount: number;
  tax_amount: number;
  amount_credited: number;
  lines: InvoiceLine[];
  taxes: TaxPart[];
  seller: InvoiceParty;
  /** Masked unless expand[]=customer_pii. */
  buyer?: InvoiceParty;
  place_of_supply?: { code: string; name: string };
  reason?: string;
  note?: string;
  /** The customer's printable page. Anyone with the link can open it. */
  url?: string;
  livemode: boolean;
  created_at: Timestamp;
}

export interface InvoiceLineInput {
  description: string;
  code?: string;
  quantity?: number;
  unit?: string;
  amount: number;
  tax_rate?: number;
}

export interface InvoiceRequest {
  buyer?: InvoiceParty;
  lines?: InvoiceLineInput[];
  /** GST state code, or 96 for other countries. */
  place_of_supply?: string;
  note?: string;
}

/** tenant.settings.invoicing (internal/tenant Invoicing). Rates in basis points. */
export interface InvoicingSettings {
  automatic?: boolean;
  legal_name: string;
  address: Address;
  tax_id?: string;
  tax_name?: string;
  tax_rate?: number;
  foreign_tax_rate?: number | null;
  code?: string;
  prefix?: string;
  credit_prefix?: string;
  assume_home_state?: boolean;
  email?: boolean;
  note?: string;
}

export interface PaymentMethodToken {
  id: Id;
  object?: string;
  type: PaymentMethodType;
  card?: { brand?: string; last4?: string; exp_month?: number; exp_year?: number; issuer_country?: string };
  upi?: { vpa_masked?: string; payer_vpa_masked?: string };
  connection_id: Id;
  provider_token_kind: Open<'provider_token' | 'network_token'>;
  portable: boolean;
  created_at?: Timestamp;
}

export type MandateStatus = Open<
  | 'created'
  | 'requires_customer_action'
  | 'pending_confirmation'
  | 'active'
  | 'paused'
  | 'revoked'
  | 'expired'
  | 'failed'
>;

export interface Mandate {
  id: Id;
  object: 'mandate';
  customer_id: Id;
  connection_id: Id;
  provider: string;
  method: { type: PaymentMethodType; [key: string]: unknown };
  status: MandateStatus;
  amount_rule: Open<'max' | 'fixed'>;
  max_amount: number;
  currency: string;
  frequency: Open<'monthly' | 'weekly' | 'daily' | 'yearly' | 'as_presented'>;
  start_at?: Timestamp;
  end_at?: Timestamp;
  provider_mandate_id?: string;
  next_action?: NextAction;
  /** Page where the customer approves the mandate. */
  checkout_url?: string;
  setup_payment_id?: Id;
  /** Until then the customer can start the approval again. */
  approve_by?: Timestamp;
  /** The provider accepted a revocation and has not confirmed it yet. */
  revoke_requested_at?: Timestamp;
  failure_code?: string;
  failure_message?: string;
  created_at: Timestamp;
  livemode: boolean;
}

export interface Plan {
  id: Id;
  object: 'plan';
  name: string;
  description: string;
  amount: number;
  currency: string;
  frequency: Open<'daily' | 'weekly' | 'monthly' | 'quarterly' | 'half_yearly' | 'yearly'>;
  trial_days: number;
  active: boolean;
  created_at: Timestamp;
}

/** Where a coupon can be used. */
export type CouponUse = 'subscriptions' | 'payment_pages';

/** A discount for subscriptions, payment pages or both. Its terms never change. */
export interface Coupon {
  id: Id;
  object: 'coupon';
  /** What a customer types, in capitals. */
  code?: string;
  name: string;
  /** Basis points: 1000 is 10%. Or `amount_off` in `currency`. */
  percent_off?: number;
  amount_off?: number;
  currency?: string;
  duration: Open<'once' | 'repeating' | 'forever'>;
  duration_periods?: number;
  max_redemptions?: number;
  redeem_by?: Timestamp;
  times_redeemed: number;
  active: boolean;
  /** Absent before discount codes on payment pages: subscriptions only. `payment_pages` needs a code. */
  applies_to?: Open<CouponUse>[];
  created_at: Timestamp;
}

export interface Subscription {
  id: Id;
  object: 'subscription';
  customer_id: Id;
  plan_id: Id;
  plan_name: string;
  mandate_id: Id;
  status: Open<'incomplete' | 'active' | 'past_due' | 'unpaid' | 'paused' | 'cancelled' | 'completed'>;
  amount: number;
  currency: string;
  frequency: Plan['frequency'];
  current_period_start?: Timestamp;
  current_period_end?: Timestamp;
  next_billing_at?: Timestamp;
  total_cycles?: number;
  cycles: number;
  cancel_at_period_end: boolean;
  cancelled_at?: Timestamp;
  cancellation_reason?: string;
  /** `mandate`: the customer or their bank paused the mandate. */
  pause_reason?: Open<'merchant' | 'mandate'>;
  /** The customer's own page: payments, pay a failed one, cancel. */
  manage_url?: string;
  /** Page where the customer approves, while the subscription is incomplete. */
  checkout_url?: string;
  /** The mandate the subscription moves to once the customer approves it; until then it debits `mandate_id`. */
  pending_mandate?: { id: Id; approve_by: Timestamp; checkout_url?: string };
  /** Added to the next payment by prorated plan changes. Negative: a credit, which carries over. */
  pending_amount: number;
  pending_lines: SubscriptionLine[];
  /** The credit an ended subscription had left that is not refunded yet; 0 while it lives. */
  refundable_credit: number;
  /** The coupon that reduces the next payments: `coupon_periods_left` of them, or all when absent. */
  coupon_id?: Id;
  coupon_periods_left?: number;
  /** The split plan of each payment, by percent. */
  transfers?: TransferPlanItem[];
  livemode: boolean;
  created_at: Timestamp;
}

/** One part of a subscription payment. A credit is negative. */
export interface SubscriptionLine {
  description: string;
  amount: number;
  period_start?: Timestamp;
  period_end?: Timestamp;
}

/** What a change of plan with proration would add to the next payment. */
export interface PlanChangePreview {
  object: 'plan_change_preview';
  plan_id: Id;
  /** The credit for the unused time and the charge for the rest of the period. Empty when no period is running. */
  proration: SubscriptionLine[];
  proration_amount: number;
  next_payment_amount: number;
  currency: string;
  next_billing_at?: Timestamp;
}

export interface SubscriptionCharge {
  id: Id;
  object: 'subscription_charge';
  cycle: number;
  period_start: Timestamp;
  period_end: Timestamp;
  /** 0: a credit paid it, without a debit. */
  amount: number;
  currency: string;
  /** They add up to the amount. Empty for charges made before plan changes with proration. */
  lines: SubscriptionLine[];
  status: Open<'processing' | 'retrying' | 'paid' | 'unpaid' | 'void'>;
  attempts: number;
  next_attempt_at?: Timestamp;
  payment_id?: Id;
  duplicate_payment_id?: Id;
  pay_url?: string;
  failure_code?: string;
  failure_message?: string;
}

// ---------------------------------------------------------------------------
// Disputes
// ---------------------------------------------------------------------------

export type DisputeStatus = Open<
  'needs_response' | 'under_review' | 'won' | 'lost' | 'accepted' | 'warning_needs_response' | 'warning_closed'
>;

export interface Dispute {
  id: Id;
  object: 'dispute';
  payment_id: Id;
  attempt_id: Id;
  connection_id: Id;
  provider: string;
  provider_dispute_id: string;
  amount: number;
  currency: string;
  reason: string;
  network_reason_code?: string;
  status: DisputeStatus;
  evidence_due_by?: Timestamp;
  evidence_submitted_at?: Timestamp;
  evidence?: {
    file_ids: Id[];
    file_types?: Record<Id, string>;
    evidence: Record<string, string>;
    /** The provider's defence reason chosen for this answer. */
    defense_reason?: string;
    /** The provider's document type of each file, by file ID. */
    document_types?: Record<Id, string>;
    handled_externally?: boolean;
    submission_pending_since?: Timestamp;
    accept_pending_since?: Timestamp;
  };
  /** Only on a single dispute that needs a response. */
  answer?: DisputeAnswer;
  closed_at?: Timestamp;
  created_at: Timestamp;
  updated_at: Timestamp;
  livemode?: boolean;
}

/** How a dispute can be answered through PayMesh. */
export interface DisputeAnswer {
  evidence: boolean;
  accept: boolean;
  file_types: string[];
  one_file_per_type: boolean;
  file_required: boolean;
  max_text: number;
  max_file_bytes: number;
  /** The evidence needs a defence reason (GET /v1/disputes/{id}/defense_reasons) and a document type for each file. */
  defense_reasons?: boolean;
  /** The provider takes documents only; evidence text is refused. */
  no_text?: boolean;
  /** File content types the provider takes; empty means every type PayMesh accepts. */
  content_types?: string[];
}

/** `required` and `optional` take one file, `one_or_more` several. */
export type DocumentRequirement = Open<'required' | 'one_or_more' | 'optional' | 'alternative'>;

/** A provider's defence reason for a dispute (Adyen). */
export interface DisputeDefenseReason {
  object: 'defense_reason';
  code: string;
  /** The provider already has what this reason needs. */
  satisfied: boolean;
  documents: {
    code: string;
    requirement: DocumentRequirement;
    /** The provider already holds such a document for this dispute. */
    available?: boolean;
  }[];
}

/** Body for POST /v1/disputes/{id}/evidence. */
export interface DisputeEvidenceRequest {
  evidence?: Record<string, string | null>;
  file_ids?: Id[];
  file_types?: Record<Id, string>;
  /** An empty string removes the saved one. */
  defense_reason?: string;
  document_types?: Record<Id, string>;
  submit?: boolean;
  handled_externally?: boolean;
}

// ---------------------------------------------------------------------------
// Events
// ---------------------------------------------------------------------------

export interface PayMeshEvent {
  id: Id;
  object: 'event';
  type: string;
  api_version: string;
  created_at: Timestamp;
  livemode: boolean;
  tenant_id: Id;
  data: { object: Record<string, unknown>; previous_attributes?: Record<string, unknown> };
  sequence: number;
}

// ---------------------------------------------------------------------------
// Providers / connections / adapters
// ---------------------------------------------------------------------------

export type Maturity = Open<
  'planned' | 'experimental' | 'sandbox_verified' | 'test_account_verified' | 'production_verified' | 'deprecated'
>;

export interface FeeScheduleRow {
  method: string;
  network?: string;
  percent_bps: number;
  fixed: number;
  tax_bps?: number;
  currency?: string;
}

export interface Connection {
  id: Id;
  object: 'provider_connection';
  provider: string;
  display_name: string;
  environment: Environment;
  status: Open<'active' | 'disabled_for_new_payments' | 'disabled'>;
  enabled_methods: string[];
  currencies: string[];
  limits: Record<string, { min_amount?: number; max_amount?: number } & Record<string, unknown>>;
  fees: FeeScheduleRow[];
  settings: Record<string, unknown>;
  allow_experimental: boolean;
  credential_fingerprint: string;
  /** Names of the credentials that are stored; never their values. */
  credential_fields?: string[];
  webhook_url: string;
  adapter: { code: string; version: string; maturity: Maturity };
  /** When the last step of the connection check passed; absent until all have. */
  verified_at?: Timestamp;
  created_at: Timestamp;
  updated_at: Timestamp;
}

export interface ConnectionCheckStep {
  name: Open<'credentials' | 'payment' | 'webhook' | 'status_lookup' | 'refund'>;
  status: Open<'passed' | 'pending' | 'failed'>;
  passed_at?: Timestamp;
  message?: string;
  payment_id?: Id;
  refund_id?: Id;
}

export interface ConnectionVerification {
  connection_id: Id;
  verified: boolean;
  verified_at?: Timestamp;
  checks: ConnectionCheckStep[];
}

export type GoLiveStatus = 'pass' | 'warn' | 'fail';

/** One check of the go-live report (GET /v1/admin/go_live). */
export interface GoLiveItem {
  id: string;
  group: 'instance' | 'providers' | 'operations' | 'security';
  title: string;
  status: GoLiveStatus;
  message: string;
  /** Dashboard path where it is fixed; absent for instance settings (environment variables). */
  fix?: string;
  objects?: { id: string; name: string; status: GoLiveStatus; detail?: string }[];
}

export interface GoLiveReport {
  object: 'go_live_report';
  ready: boolean;
  status: 'ready' | 'ready_with_warnings' | 'not_ready';
  passed: number;
  warnings: number;
  failed: number;
  items: GoLiveItem[];
  checklist_url: string;
  checked_at: Timestamp;
}

export interface CreateConnectionRequest {
  provider: string;
  display_name: string;
  environment: Environment;
  credentials: Record<string, string>;
  enabled_methods: string[];
  currencies: string[];
  limits: Record<string, { min_amount?: number; max_amount?: number }>;
  fees: FeeScheduleRow[];
  settings: Record<string, unknown>;
  allow_experimental?: boolean;
  status?: 'active' | 'disabled_for_new_payments';
  /** Live only: make it active before its connection check has passed, with a reason (audited). */
  skip_check?: boolean;
  skip_check_reason?: string;
}

export type BreakerState = Open<'closed' | 'half_open' | 'open' | 'forced_open' | 'forced_closed' | 'degraded'>;

export interface MethodHealth {
  method: string;
  state: BreakerState;
  opened_at?: Timestamp;
  window: { requests: number; provider_failures: number; failure_ratio: number; p95_ms: number };
  updated_at: Timestamp;
}

export interface ConnectionHealth {
  connection_id: Id;
  methods: MethodHealth[];
}

export interface Capability {
  name: string;
  supported: boolean;
  maturity: Maturity;
  notes?: string;
}

/** GET /v1/admin/connections/{id}/capabilities (see report: shape not pinned in notes). */
export interface ConnectionCapabilities {
  connection_id: Id;
  capabilities: Capability[];
}

export interface AdapterCredentialField {
  name: string;
  label: string;
  secret: boolean;
  optional: boolean;
  webhook?: boolean;
  /** Where to find the value at the provider. */
  help?: string;
  /** The value begins with one of these in this environment. */
  prefixes?: string[];
  /** The provider issues it once it has the webhook URL, so it is added after the connection exists. */
  after_webhook?: boolean;
}

export interface AdapterManifest {
  code: string;
  display_name: string;
  version: string;
  maturity: Maturity;
  docs_url: string;
  credentials: AdapterCredentialField[];
  settings_schema: Record<string, unknown>;
  methods: { type: string; flows: string[]; verified: boolean }[];
  currencies: string[];
  live_allowed: boolean;
  /** What to do in the provider's dashboard, in order. */
  setup?: string[];
  /** The events to choose for the webhook there. */
  webhook_events?: string[];
  /** Set for an out-of-process adapter plugin (docs/guides/plugins.md). */
  plugin?: AdapterPluginState;
}

export interface AdapterPluginState {
  kind: 'launched' | 'socket' | 'address';
  state: 'up' | 'down' | 'starting';
  since: string;
  restarts: number;
}

export interface ValidationIssue {
  path: string;
  code: string;
  message: string;
}

export interface ValidationResult {
  valid: boolean;
  issues: ValidationIssue[];
}

// ---------------------------------------------------------------------------
// Routing
// ---------------------------------------------------------------------------

export type ConditionOp = Open<
  'eq' | 'neq' | 'in' | 'not_in' | 'gt' | 'gte' | 'lt' | 'lte' | 'between' | 'prefix' | 'exists' | 'in_list'
>;

export type ConditionValue = string | number | boolean | (string | number)[] | null;

export interface LeafCondition {
  field: string;
  op: ConditionOp;
  value?: ConditionValue;
}
export interface AllCondition {
  all: Condition[];
}
export interface AnyCondition {
  any: Condition[];
}
export interface NotCondition {
  not: Condition;
}
export type Condition = LeafCondition | AllCondition | AnyCondition | NotCondition;

export type StrategyType = Open<'priority' | 'weighted' | 'lowest_cost' | 'best_success_rate' | 'fixed' | 'hybrid'>;

export interface Strategy {
  type: StrategyType;
  connections?: string[] | 'all_eligible';
  weights?: Record<string, number>;
  [key: string]: unknown;
}

export interface RoutingRule {
  id: string;
  when?: Condition;
  strategy: Strategy;
  [key: string]: unknown;
}

export interface PolicyDocument {
  name: string;
  description?: string;
  defaults?: {
    max_attempts?: number;
    failover?: {
      enabled?: boolean;
      on_codes?: string[];
      after_customer_action?: boolean;
      /** Parallel attempts while an outcome is unknown (06 §6.9.4): owner only, audited. */
      allow_parallel_on_unknown?: boolean;
      same_connection_retry?: boolean;
    };
    [key: string]: unknown;
  };
  rules: RoutingRule[];
  fallback?: Strategy;
  [key: string]: unknown;
}

export interface PolicyVersion {
  version: number;
  created_by: string;
  created_at: Timestamp;
  document_sha256: string;
}

export interface RoutingPolicy {
  id: Id;
  object: 'routing_policy';
  name: string;
  description?: string;
  active_version?: number;
  draft: PolicyDocument;
  draft_version?: number;
  versions: PolicyVersion[];
  created_at: Timestamp;
}

export interface RoutingCandidate {
  connection_id: Id;
  rank: number;
  health: BreakerState;
  estimated_fee?: number;
  weight?: number;
  score?: number;
}

export interface RoutingExclusion {
  connection_id: Id;
  reason: string;
  since?: Timestamp;
  detail?: string;
}

export interface RoutingDecision {
  id?: Id;
  payment_id?: Id;
  policy_id?: Id;
  policy_version?: number;
  matched_rule?: string | null;
  strategy?: string;
  candidates: RoutingCandidate[];
  excluded: RoutingExclusion[];
  risk?: { outcome: string; rules_evaluated?: number; reasons?: string[] };
  random_draw?: number | null;
  evaluated_at?: Timestamp;
  evaluation_ms?: number;
  explanation?: string | string[];
}

export interface SimulationPayment {
  amount: number;
  currency: string;
  payment_method: PaymentMethod;
  /** What is known about the card. */
  card?: { network?: string; issuer_country?: string; type?: string };
  ip?: string;
  customer?: Record<string, unknown>;
  metadata?: Metadata;
  channel?: string;
}

export interface SimulationRequest {
  payment: SimulationPayment;
  policy_id?: Id;
  document?: PolicyDocument;
}

// ---------------------------------------------------------------------------
// Risk
// ---------------------------------------------------------------------------

export interface RiskRule {
  id: string;
  when: Condition;
  action: Open<'allow' | 'review' | 'block'>;
  reason?: string;
  [key: string]: unknown;
}

export interface RiskRules {
  rules: RiskRule[];
  /** Absent: the account setting risk_fail_mode applies. */
  fail_mode?: Open<'open' | 'closed'>;
  effective_fail_mode?: Open<'open' | 'closed'>;
  [key: string]: unknown;
}

export interface RiskSimulationResult {
  outcome: Open<'allow' | 'review' | 'block'>;
  matched_rules?: string[];
  reasons?: string[];
  score?: number;
  [key: string]: unknown;
}

export type BlocklistName = 'vpa' | 'email_domain' | 'ip' | 'card_bin';

export interface BlocklistEntry {
  id: Id;
  object?: string;
  list: BlocklistName | string;
  value: string;
  note?: string;
  created_at: Timestamp;
}

// ---------------------------------------------------------------------------
// Webhooks
// ---------------------------------------------------------------------------

export interface PaymentLink {
  id: Id;
  object: 'payment_link';
  url: string;
  amount: number;
  currency: string;
  description?: string;
  status: Open<'active' | 'inactive' | 'expired' | 'completed'>;
  max_uses?: number | null;
  use_count: number;
  allowed_methods?: string[];
  /** Masked copy. */
  customer_notify?: { email?: string; phone?: string } | null;
  emailed_at?: Timestamp | null;
  /** SVG image, only on a single link with expand[]=qr_code. */
  qr_code?: string;
  expires_at?: Timestamp | null;
  created_at: Timestamp;
  /** The merchant's own reference, such as an invoice number; unique among its links. */
  reference?: string;
  /** The customer chooses how much to pay, until amount is paid. */
  accept_partial?: boolean;
  /** The least one part may be, except the last. */
  min_partial_amount?: number;
  /** What the link's successful payments add up to. */
  amount_paid?: number;
  /** Links paid in parts only: amount less amount_paid, at least 0. */
  amount_due?: number;
  /** Days after creation on which an unpaid live link is e-mailed again. */
  reminder_days?: number[];
  /** E-mail an unpaid live link again a day before expires_at. */
  remind_before_expiry?: boolean;
  next_reminder_at?: Timestamp | null;
  reminders_sent?: number;
  /** customer_choice: the customer chooses the amount and amount is the suggestion. */
  amount_type?: Open<'fixed' | 'customer_choice'>;
  /** customer_choice only: the least the customer may pay. */
  min_amount?: number;
  /** customer_choice only: the most the customer may pay. */
  max_amount?: number;
  /** customer_choice only: up to four amounts offered as buttons, smallest first. */
  presets?: number[];
  /** The split plan every payment of the link is made with. */
  transfers?: TransferPlanItem[];
}

// ---------------------------------------------------------------------------
// UPI QR codes
// ---------------------------------------------------------------------------

export type QRCodeStatus = 'creating' | 'active' | 'closed' | 'failed';
export type QRCodeUsage = 'single_use' | 'multiple_use';

/** A UPI QR code that customers scan to pay. Its payments are payments with qr_code_id. */
export interface QRCode {
  id: Id;
  object: 'qr_code';
  /** creating until the provider confirms the code, failed when it refused it. */
  status: Open<QRCodeStatus>;
  usage: Open<QRCodeUsage>;
  /** The fixed amount in minor units; null when the customer types the amount. */
  amount: number | null;
  currency: string;
  name?: string;
  description?: string;
  /** Unique in the account and mode. */
  reference?: string;
  customer_id?: Id;
  connection_id: Id;
  /** The adapter of the connection, e.g. razorpay. */
  provider?: string;
  /** The provider's image of the code, when it hosts one. */
  image_url?: string;
  /** The text the code encodes (upi://pay?...), when the provider gives it. */
  upi_uri?: string;
  /** An SVG image of the code drawn by PayMesh from upi_uri. Not in lists. */
  svg?: string;
  /** PayMesh closes the code then. */
  expires_at: Timestamp | null;
  close_reason?: Open<'paid' | 'closed' | 'expired'>;
  closed_at?: Timestamp;
  /** Why a failed code was not made. */
  failure_message?: string;
  payments_count: number;
  /** Their sum in minor units, before refunds. */
  amount_received: number;
  metadata: Metadata;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

/** POST /v1/qr_codes. */
export interface QRCodeCreateRequest {
  /** Default multiple_use. */
  usage?: QRCodeUsage;
  /** Needed for single_use; without it a multiple_use code lets the customer type the amount. */
  amount?: number;
  currency: string;
  name?: string;
  description?: string;
  reference?: string;
  customer_id?: Id;
  connection_id?: Id;
  /** A single_use code closes after 24 hours by default, or earlier where the provider allows less. */
  expires_at?: Timestamp;
  metadata?: Metadata;
}

/** POST /v1/qr_codes/{id}/test_payment (test mode, sandbox codes). */
export interface QRCodeTestPaymentRequest {
  /** For a code without a fixed amount. */
  amount?: number;
}

// ---------------------------------------------------------------------------
// Virtual accounts
// ---------------------------------------------------------------------------

export type VirtualAccountStatus = 'creating' | 'active' | 'closed' | 'failed';
export type VirtualAccountReceiver = 'bank_account' | 'vpa';
/** How the money was sent to a virtual account. */
export type BankTransferMode = 'NEFT' | 'RTGS' | 'IMPS' | 'UPI';

/** A bank account number (and IFSC), or a UPI ID, that customers pay into. Its credits are payments with virtual_account_id. */
export interface VirtualAccount {
  id: Id;
  object: 'virtual_account';
  /** creating until the provider confirms the account, failed when it refused it. */
  status: Open<VirtualAccountStatus>;
  receivers: Open<VirtualAccountReceiver>[];
  /** Where customers send a bank transfer. Not secret: it goes on the invoice. */
  bank_account?: { account_number: string; ifsc: string; bank_name?: string; beneficiary_name?: string };
  /** The UPI ID customers can pay, for a vpa receiver. */
  vpa?: string;
  currency: string;
  name?: string;
  description?: string;
  /** Unique in the account and mode; credits start their order_id with it. */
  reference?: string;
  customer_id?: Id;
  connection_id: Id;
  /** The adapter of the connection, e.g. razorpay. */
  provider?: string;
  /** The account closes then. */
  expires_at: Timestamp | null;
  /** idle: the provider closed it after long without credits. */
  close_reason?: Open<'closed' | 'expired' | 'idle'>;
  closed_at?: Timestamp;
  /** Why a failed account was not opened. */
  failure_message?: string;
  /** Credits received. */
  payments_count: number;
  /** Their sum in minor units, before refunds. */
  amount_received: number;
  metadata: Metadata;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

/** POST /v1/virtual_accounts. */
export interface VirtualAccountCreateRequest {
  /** Default ['bank_account']. */
  receivers?: VirtualAccountReceiver[];
  /** Default INR. */
  currency?: string;
  name?: string;
  description?: string;
  reference?: string;
  customer_id?: Id;
  connection_id?: Id;
  /** Razorpay: at least 15 minutes ahead; without it Razorpay closes the account after 90 days unused. */
  expires_at?: Timestamp;
  metadata?: Metadata;
}

/** POST /v1/virtual_accounts/{id}/test_transfer (test mode, sandbox accounts). */
export interface VirtualAccountTestTransferRequest {
  amount: number;
  /** Default NEFT; UPI only for an account with a UPI ID. */
  mode?: BankTransferMode;
}

// ---------------------------------------------------------------------------
// Transfers (split payments)
// ---------------------------------------------------------------------------

export type TransferRecipientStatus = 'active' | 'disabled';
export type TransferStatus = 'creating' | 'pending' | 'processed' | 'failed' | 'reversed' | 'partially_reversed';
export type TransferReversalStatus = 'creating' | 'succeeded' | 'failed';

/** An account at the provider (e.g. a Razorpay Route linked account) that payments can be transferred to. */
export interface TransferRecipient {
  id: Id;
  object: 'transfer_recipient';
  connection_id: Id;
  /** The provider's id of the account, e.g. Razorpay's acc_.... */
  provider_account_id: string;
  name: string;
  /** Unique in the account and mode. */
  reference?: string;
  /** A disabled recipient takes no new transfers. */
  status: Open<TransferRecipientStatus>;
  metadata: Metadata;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

/** POST /v1/transfer_recipients (connections:write; live mode asks a dashboard user for the password). */
export interface TransferRecipientCreateRequest {
  /** Default: the first active connection, in routing order, whose provider makes transfers. */
  connection_id?: Id;
  provider_account_id: string;
  name: string;
  reference?: string;
  metadata?: Metadata;
}

/** PATCH /v1/transfer_recipients/{id}; enabling in live mode asks for the password. */
export interface TransferRecipientUpdateRequest {
  name?: string;
  status?: TransferRecipientStatus;
  metadata?: Metadata;
}

/** Part of a payment sent on to a recipient account. */
export interface Transfer {
  id: Id;
  object: 'transfer';
  payment_id: Id;
  recipient_id: Id;
  /** Minor units. */
  amount: number;
  currency: string;
  /** creating until the provider confirms it. */
  status: Open<TransferStatus>;
  amount_reversed: number;
  on_hold: boolean;
  /** Null: held until released (or not held). */
  hold_until: Timestamp | null;
  /** The provider's settlement status of the recipient's money (pending, on_hold, settled). */
  settlement_status?: string;
  /** provider_unconfirmed: the provider never showed the transfer within a day. */
  failure_code?: string;
  failure_message?: string;
  description?: string;
  metadata: Metadata;
  livemode: boolean;
  created_at: Timestamp;
  processed_at?: Timestamp;
}

/** One transfer of POST /v1/payments/{id}/transfers. */
export interface TransferInput {
  recipient_id: Id;
  amount: number;
  on_hold?: boolean;
  /** Needs on_hold; at most a year ahead. */
  hold_until?: Timestamp;
  description?: string;
  metadata?: Metadata;
}

/** POST /v1/payments/{id}/transfers: 1 to 10 transfers. */
export interface TransferCreateRequest {
  transfers: TransferInput[];
}

/** Money taken back from a transfer's recipient. */
export interface TransferReversal {
  id: Id;
  object: 'transfer_reversal';
  transfer_id: Id;
  amount: number;
  status: Open<TransferReversalStatus>;
  failure_message?: string;
  /** The refund that took this back (reverse_transfers). */
  refund_id?: Id;
  livemode: boolean;
  created_at: Timestamp;
}

export type TransferEntryType = 'transfer' | 'reversal';

/** One movement of a recipient's money: a line of their statement (GET /v1/transfer_entries). */
export interface TransferEntry {
  id: Id;
  object: 'transfer_entry';
  type: Open<TransferEntryType>;
  recipient_id: Id;
  transfer_id: Id;
  payment_id: Id;
  order_id?: string;
  /** Absent for a reversal made in the provider's dashboard. */
  reversal_id?: Id;
  refund_id?: Id;
  /** Negative when taken back. */
  amount: number;
  currency: string;
  description?: string;
  livemode: boolean;
  created_at: Timestamp;
}

/** What moved in a period for one recipient and currency, or for a currency (GET /v1/transfer_totals). */
export interface TransferTotal {
  id: string;
  object: 'transfer_total';
  recipient_id?: Id;
  recipient_name?: string;
  recipient_reference?: string;
  currency: string;
  transferred: number;
  transfer_count: number;
  reversed: number;
  reversal_count: number;
  /** Negative when more was taken back than sent. */
  net: number;
  livemode: boolean;
}

export type RefundTransferReversalStatus = 'pending' | 'reversing' | 'done' | 'failed' | 'skipped';

/** GET /v1/refunds/{id}/transfer_reversal: how a refund made with reverse_transfers took the transfers back. */
export interface RefundTransferReversal {
  object: 'refund_transfer_reversal';
  refund_id: Id;
  payment_id: Id;
  /** pending until the refund succeeds; reversing, then done or failed (failure_message); skipped when the refund did not succeed. */
  status: Open<RefundTransferReversalStatus>;
  reversal_ids: Id[];
  failure_message?: string;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

/** POST /v1/transfers/{id}/reversals. */
export interface TransferReversalCreateRequest {
  /** Default: all that is left of the transfer. */
  amount?: number;
}

/** POST /v1/transfers/{id}/hold. */
export interface TransferHoldRequest {
  /** Default: until released; at most a year ahead. */
  hold_until?: Timestamp;
}

/** One transfer of a split plan, made once the payment is captured. Either amount or percent. */
export interface TransferPlanItem {
  recipient_id: Id;
  /** Minor units. */
  amount?: number;
  /** Of the captured amount, at most two decimals, rounded down to the minor unit. */
  percent?: number;
  on_hold?: boolean;
  /** With on_hold: released this many days after the transfer is made; 0 holds it until released. */
  hold_days?: number;
  description?: string;
}

export type TransferPlanStatus = 'pending' | 'done' | 'failed' | 'skipped';

/** GET /v1/payments/{id}/transfer_plan: the split plan of a payment and what became of it. */
export interface TransferPlan {
  object: 'transfer_plan';
  payment_id: Id;
  /** pending until the payment is captured; done (transfer_ids), failed (failure_message), or skipped when it never was. */
  status: Open<TransferPlanStatus>;
  transfers: TransferPlanItem[];
  transfer_ids: Id[];
  failure_message?: string;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

// ---------------------------------------------------------------------------
// Payment pages and batches
// ---------------------------------------------------------------------------

export interface PaymentPageItem {
  id: Id;
  name: string;
  description?: string;
  /** customer_choice: the customer types the amount and amount is the suggestion. */
  amount_type: Open<'fixed' | 'customer_choice'>;
  amount: number;
  min_amount?: number;
  max_amount?: number;
  required: boolean;
  max_quantity: number;
  /** How many can be sold in all; null for no limit. */
  stock?: number | null;
  sold: number;
  /** The item's own split plan, in place of the page's. */
  transfers?: TransferPlanItem[];
}

export type AskFor = 'required' | 'optional' | 'off';

export interface PaymentPageCustomerFields {
  name?: Open<AskFor>;
  email?: Open<AskFor>;
  phone?: Open<AskFor>;
}

export interface PaymentPageField {
  key: string;
  label: string;
  type?: Open<'text' | 'textarea' | 'number' | 'date' | 'select' | 'checkbox'>;
  required?: boolean;
  /** The choices of a select. */
  options?: string[];
}

export interface PaymentPage {
  id: Id;
  object: 'payment_page';
  /** The public address. */
  url: string;
  slug: string;
  status: Open<'active' | 'inactive' | 'expired'>;
  title: string;
  description?: string;
  currency: string;
  items: PaymentPageItem[];
  customer_fields: PaymentPageCustomerFields;
  fields: PaymentPageField[];
  button_text?: string;
  success_message?: string;
  theme_color?: string;
  /** The page asks for a discount code: coupons whose applies_to lists payment_pages. */
  allow_coupons?: boolean;
  allowed_methods?: string[];
  return_url?: string;
  metadata?: Metadata;
  expires_at?: Timestamp | null;
  orders_paid: number;
  /** What paid orders add up to, refunds not deducted. */
  amount_paid: number;
  /** The split plan of each order's payment, by percent. */
  transfers?: TransferPlanItem[];
  /** SVG image, only on a single page with expand[]=qr_code. */
  qr_code?: string;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

/** What a discount code took off an order. */
export interface PaymentPageOrderDiscount {
  coupon_id: Id;
  code: string;
  amount: number;
}

export interface PaymentPageOrder {
  id: Id;
  object: 'payment_page_order';
  payment_page_id: Id;
  checkout_session_id: Id;
  payment_id?: Id;
  /** An open order has not been paid: its customer may still be paying, or may have left. */
  status: Open<'open' | 'paid'>;
  /** What the customer pays: after the discount. */
  amount: number;
  currency: string;
  discount?: PaymentPageOrderDiscount;
  /** `restocked`: how many of `quantity` were put back into the item's stock. */
  lines: { item_id: Id; name: string; unit_amount: number; quantity: number; amount: number; restocked?: number }[];
  /** Masked without expand[]=customer_pii. */
  customer?: { name?: string; email?: string; phone?: string };
  /** With expand[]=customer_pii only. */
  answers?: { key: string; label: string; value: string }[];
  paid_at?: Timestamp | null;
  livemode: boolean;
  created_at: Timestamp;
}

export type BatchType = 'payment_links' | 'refunds';
export type BatchStatus = Open<'pending' | 'running' | 'completed' | 'cancelled'>;

export interface Batch {
  id: Id;
  object: 'batch';
  type: Open<BatchType>;
  name?: string;
  status: BatchStatus;
  /** Why PayMesh stopped the batch. */
  error?: string;
  total: number;
  pending: number;
  created: number;
  failed: number;
  skipped: number;
  /** The batch waits for a limit and goes on then. */
  wait_until?: Timestamp;
  wait_reason?: string;
  livemode: boolean;
  created_at: Timestamp;
  completed_at?: Timestamp | null;
}

export interface BatchRow {
  id: Id;
  object: 'batch_row';
  /** The row's place in the request, from 1. */
  row_number: number;
  status: Open<'pending' | 'created' | 'failed' | 'skipped'>;
  /** The payment link or refund made. */
  object_id?: Id;
  /** The payment link's URL. */
  url?: string;
  error?: { code: string; param?: string; message: string };
  amount?: number;
  /** Always for payment links. For a refund: the payment's once the refund is made; before, only when the request gave it. */
  currency?: string;
  /** The link's reference or the refund's refund_reference. */
  reference?: string;
  payment_id?: Id;
  order_id?: string;
}

/** A row of a batch of refunds names its payment by payment_id or order_id. */
export interface BatchRefundRow {
  payment_id?: string;
  order_id?: string;
  /** Without it, all that can still be refunded. */
  amount?: number;
  /** The currency of amount: the row fails if the payment is in another one. */
  currency?: string;
  reason?: string;
  refund_reference?: string;
  /** Takes the payment's transfers back in proportion. */
  reverse_transfers?: boolean;
}

export interface Alert {
  id: Id;
  object: 'alert';
  kind: string;
  severity: Open<'warning' | 'critical'>;
  status: Open<'open' | 'ended'>;
  summary: string;
  details: Record<string, unknown>;
  url: string;
  opened_at: Timestamp;
  ended_at: Timestamp | null;
}

export interface AlertChannel {
  id: Id;
  object: 'alert_channel';
  type: Open<'email' | 'slack' | 'teams' | 'webhook'>;
  name: string;
  target: string;
  alerts: string[];
  status: Open<'active' | 'paused'>;
  last_sent_at: Timestamp | null;
  last_error: string | null;
  last_error_at: Timestamp | null;
  created_at: Timestamp;
  secret?: string;
}

export interface AlertChannelTest {
  object: 'alert_channel_test';
  sent: boolean;
  error: string | null;
}

/** A message_endpoint: the merchant's own URL that sends SMS or WhatsApp messages to customers. */
export interface MessageEndpoint {
  id: Id;
  object: 'message_endpoint';
  channel: Open<'sms' | 'whatsapp'>;
  /** The host of the URL; the URL itself is kept secret. */
  target: string;
  kinds: string[];
  status: Open<'active' | 'paused'>;
  last_sent_at: Timestamp | null;
  last_error: string | null;
  last_error_at: Timestamp | null;
  livemode: boolean;
  created_at: Timestamp;
  /** Only in the answer that created it. */
  secret?: string;
  deleted?: boolean;
}

export interface MessageEndpointTest {
  object: 'message_endpoint_test';
  message_id: Id;
  delivered: boolean;
  error?: string;
}

/** A customer_message: what was sent, with the phone number masked and without its text. */
export interface CustomerMessage {
  id: Id;
  object: 'customer_message';
  endpoint_id: Id;
  channel: Open<'sms' | 'whatsapp'>;
  kind: string;
  object_type: string;
  object_id: string;
  to: string;
  status: Open<'queued' | 'sent' | 'failed'>;
  attempts: number;
  last_error: string | null;
  livemode: boolean;
  created_at: Timestamp;
  sent_at: Timestamp | null;
}

export interface WebhookEndpoint {
  id: Id;
  object: 'webhook_endpoint';
  url: string;
  events: string[];
  api_version: string;
  description?: string;
  /** `disabled` is set only by PayMesh (auto-disable); resume re-enables it. */
  status: Open<'active' | 'paused' | 'disabled'>;
  /** Why PayMesh disabled the endpoint; cleared on resume. */
  disabled_reason?: string;
  last_success_at?: Timestamp;
  /** First failure since the last success; the auto-disable window counts from here. */
  failing_since?: Timestamp;
  secret?: string;
  created_at: Timestamp;
}

export interface WebhookDelivery {
  id: Id;
  endpoint_id: Id;
  event_id: Id;
  event_type: string;
  status: Open<'pending' | 'succeeded' | 'failed' | 'dead'>;
  attempt_count: number;
  next_attempt_at?: Timestamp;
  last_status_code?: number;
  last_error?: string;
  last_response_excerpt?: string;
  delivered_at?: Timestamp;
  created_at: Timestamp;
}

// ---------------------------------------------------------------------------
// Reconciliation and files
// ---------------------------------------------------------------------------

export type ReconOutcome = Open<
  | 'matched'
  | 'missing_in_paymesh'
  | 'missing_at_provider'
  | 'status_mismatch'
  | 'amount_mismatch'
  | 'currency_mismatch'
  | 'duplicate'
  | 'refund_mismatch'
  | 'fee_mismatch'
  | 'unsettled_overdue'
  | 'settlement_mismatch'
  | 'bank_missing'
>;

export interface ReconciliationRun {
  id: Id;
  object: 'reconciliation_run';
  connection_id: Id;
  source: Open<'provider_api' | 'file'>;
  file_id?: Id;
  period_start: Timestamp;
  period_end: Timestamp;
  status: Open<'queued' | 'running' | 'completed' | 'failed'>;
  summary?: {
    counts: Record<string, number>;
    amounts: Record<string, number>;
    fees_actual: number;
    fees_estimated: number;
    net_settled: number;
    unreadable?: number;
    currency?: string;
  };
  /** Who started the run; `provider_report`: a report the provider announced, downloaded and imported by PayMesh. */
  origin?: Open<'manual' | 'scheduled' | 'provider_report'>;
  created_at: Timestamp;
  completed_at?: Timestamp;
}

export type ReconResolution = 'accept_provider' | 'accept_paymesh' | 'link_to_attempt' | 'write_off' | 'ignore';

export interface ReconciliationItem {
  id: Id;
  run_id: Id;
  outcome: ReconOutcome;
  paymesh_object_type?: string;
  paymesh_object_id?: Id;
  details: Record<string, unknown>;
  resolution?: ReconResolution | string;
  resolved_by?: string;
  resolved_at?: Timestamp;
  note?: string;
}

export interface FeeAuditRow {
  connection_id: Id;
  method: string;
  currency?: string;
  n: number;
  actual_fees: number;
  estimated_fees: number;
  drift: number;
}

/** A provider payout. `state` is PayMesh's word for the provider's `status`. */
export interface Settlement {
  id: Id;
  object: 'settlement';
  connection_id: Id;
  provider: string;
  provider_settlement_id: string;
  state: Open<'in_transit' | 'paid' | 'failed' | 'unknown'>;
  status?: string;
  currency: string;
  gross?: number;
  refunds?: number;
  chargebacks?: number;
  fees?: number;
  tax?: number;
  adjustments?: number;
  net: number;
  item_count: number;
  utr?: string;
  settled_at?: Timestamp;
  bank_status: Open<'unconfirmed' | 'received' | 'missing'>;
  bank_note?: string;
  bank_checked_by?: string;
  bank_checked_at?: Timestamp;
  created_at: Timestamp;
}

export interface SettlementTransaction {
  id: string;
  kind: string;
  amount: number;
  currency: string;
  fee?: number;
  tax?: number;
  net?: number;
  provider_payment_id?: string;
  provider_refund_id?: string;
  payment_id?: Id;
  refund_id?: Id;
  occurred_at?: Timestamp;
}

export interface SettlementSummaryRow {
  connection_id: Id;
  provider: string;
  currency: string;
  paid: number;
  paid_count: number;
  in_transit: number;
  in_transit_count: number;
  failed_count: number;
  missing_count: number;
  waiting?: number;
  waiting_count?: number;
  waiting_partial?: boolean;
  late?: number;
  late_count?: number;
  settlement_days: number;
  latest_settled_at?: Timestamp;
}

/** GET /v1/admin/reconciliation/fee_audit. */
export interface FeeAuditReport {
  from?: Timestamp;
  to?: Timestamp;
  rows: FeeAuditRow[];
}

export interface FileObject {
  id: Id;
  object?: 'file';
  purpose: string;
  filename?: string;
  size?: number;
  sha256?: string;
  created_at?: Timestamp;
}

// ---------------------------------------------------------------------------
// Analytics
// ---------------------------------------------------------------------------

export interface AnalyticsSummaryRow {
  connection_id?: Id;
  provider?: string;
  method?: string;
  attempts: number;
  succeeded: number;
  failed: number;
  abandoned: number;
  success_rate: number;
  success_rate_ci: [number, number];
  enough_data: boolean;
  latency_p50_ms: number;
  latency_p95_ms: number;
  amount_succeeded: number;
  estimated_fees: number;
  currency?: string;
}

export interface AnalyticsSummary {
  from: Timestamp;
  to: Timestamp;
  rows: AnalyticsSummaryRow[];
  /** Set while days are still being counted after an upgrade: later days are not complete. */
  counted_until?: Timestamp;
}

export interface TimeseriesPoint {
  t: Timestamp;
  value: number;
  n: number;
}

export interface Timeseries {
  metric: string;
  interval: string;
  points: TimeseriesPoint[];
  counted_until?: Timestamp;
}

/** GET /v1/admin/analytics/subscriptions: one period (day, week or month in the account's time zone). Amounts in minor units. */
export interface SubscriptionMetricsPeriod {
  start: Timestamp;
  end: Timestamp;
  mrr_start: number;
  mrr_end: number;
  new: number;
  expansion: number;
  reactivation: number;
  /** Negative. */
  contraction: number;
  /** Negative. */
  churn: number;
  net_new: number;
  subscriptions_start: number;
  subscriptions_end: number;
  new_subscriptions: number;
  churned_subscriptions: number;
  /** Fraction (0.05 is 5%); null when the period started with no subscriptions. */
  subscription_churn_rate: number | null;
  /** (churn + contraction) ÷ mrr_start as a positive fraction; null when the period started with no MRR. */
  revenue_churn_rate: number | null;
}

export type SubscriptionMetricsInterval = 'day' | 'week' | 'month';

export interface SubscriptionMetrics {
  object: 'subscription_metrics';
  currency: string;
  timezone: string;
  interval: SubscriptionMetricsInterval;
  from: Timestamp;
  to: Timestamp;
  current: { mrr: number; arr: number; subscriptions: number; customers: number; arpu: number };
  periods: SubscriptionMetricsPeriod[];
}

/** GET /v1/admin/analytics/revenue: the totals of a period. Amounts in minor units; rates are fractions. */
export interface AnalyticsRevenueKPIs {
  payments: number;
  succeeded: number;
  failed: number;
  /** Succeeded / payments that reached a provider and ended. */
  success_rate: number;
  gross_volume: number;
  average_order_value: number;
  refunds: number;
  refunded_amount: number;
  /** refunded_amount / gross_volume. */
  refund_rate: number;
  disputes: number;
  disputed_amount: number;
  disputes_lost_amount: number;
  /** disputes / succeeded. */
  dispute_rate: number;
  /** gross_volume − refunded_amount − disputes_lost_amount. */
  net_volume: number;
  fees_reported: number;
  estimated_fees: number;
  /** Distinct customers with a succeeded payment. */
  customers: number;
}

export type AnalyticsInterval = 'day' | 'week' | 'month';

export interface AnalyticsRevenuePeriod {
  start: Timestamp;
  end: Timestamp;
  payments: number;
  succeeded: number;
  success_rate: number;
  gross_volume: number;
  refunded_amount: number;
  disputes_lost_amount: number;
  net_volume: number;
  average_order_value: number;
}

export interface AnalyticsRevenue {
  object: 'analytics_revenue';
  currency: string;
  timezone: string;
  interval: AnalyticsInterval;
  from: Timestamp;
  to: Timestamp;
  current: AnalyticsRevenueKPIs;
  previous: AnalyticsRevenueKPIs;
  /** Amounts and counts: fractions (0.12 is 12% more), null when the period before had none. Rates: differences. */
  change: {
    gross_volume: number | null;
    net_volume: number | null;
    succeeded: number | null;
    average_order_value: number | null;
    customers: number | null;
    success_rate: number;
    refund_rate: number;
    dispute_rate: number;
  };
  periods: AnalyticsRevenuePeriod[];
  label: string;
}

export type AnalyticsBreakdownDimension =
  | 'method'
  | 'provider'
  | 'connection'
  | 'source'
  | 'channel'
  | 'card_network'
  | 'card_type'
  | 'card_country'
  | 'upi_app'
  | 'bank'
  | 'wallet'
  | 'failure_code'
  | 'failure_category'
  | 'hour_of_day'
  | 'day_of_week'
  | 'weekday_hour';

export interface AnalyticsBreakdownRow {
  /** Empty when the payments have none (no card network reported, say); "other" for the rest. */
  key: string;
  /** A connection's display name, a weekday. */
  label?: string;
  /** The adapter of a connection row. */
  provider?: string;
  payments: number;
  succeeded: number;
  failed: number;
  success_rate: number;
  gross_volume: number;
  failed_amount: number;
  average_order_value: number;
  payment_share: number;
  volume_share: number;
}

export interface AnalyticsBreakdown {
  object: 'analytics_breakdown';
  dimension: AnalyticsBreakdownDimension;
  currency: string;
  timezone: string;
  from: Timestamp;
  to: Timestamp;
  rows: AnalyticsBreakdownRow[];
  other?: AnalyticsBreakdownRow;
  label: string;
}

export interface AnalyticsTopCustomer {
  customer_id: Id;
  reference?: string;
  payments: number;
  gross_volume: number;
  lifetime_value: number;
  first_paid_at: Timestamp;
  last_paid_at: Timestamp;
}

export interface AnalyticsCustomers {
  object: 'analytics_customers';
  currency: string;
  timezone: string;
  from: Timestamp;
  to: Timestamp;
  paying_customers: number;
  new_customers: number;
  returning_customers: number;
  repeat_customers: number;
  repeat_rate: number;
  customers_created: number;
  revenue_per_customer: number;
  payments_per_customer: number;
  average_lifetime_value: number;
  guest_payments: number;
  guest_volume: number;
  customer_volume: number;
  top_customers: AnalyticsTopCustomer[];
  label: string;
}

export interface AnalyticsFunnelStep {
  step: string;
  count: number;
  /** The count over the first step's. */
  rate: number;
}

export interface AnalyticsFunnel {
  object: 'analytics_funnel';
  from: Timestamp;
  to: Timestamp;
  checkout: AnalyticsFunnelStep[];
  checkout_closed: number;
  payments: AnalyticsFunnelStep[];
  failed: number;
  abandoned: number;
  pending: number;
  /** Succeeded payments that needed more than one attempt (failover or reattempt). */
  recovered_by_retry: number;
  payment_links: AnalyticsFunnelStep[];
  label: string;
}

export type MrrMovementKind = 'new' | 'expansion' | 'contraction' | 'churn' | 'reactivation';

export interface MrrMovement {
  id: Id;
  object: 'mrr_movement';
  subscription_id: Id;
  customer_id: Id;
  plan_id: Id;
  currency: string;
  kind: MrrMovementKind;
  /** Change in minor units, never 0. */
  mrr_delta: number;
  mrr_after: number;
  /** 1 when the subscription starts counting, -1 when it stops. */
  subscriber_delta: number;
  /** The subscription's status after the change. */
  status: string;
  occurred_at: Timestamp;
  livemode: boolean;
}

export interface Overview {
  today: { payments: number; amount_succeeded: number; success_rate: number; currency?: string };
  by_method: { method: string; success_rate: number; n: number }[];
  breakers_open: { connection_id: Id; method: string; since: Timestamp }[];
  unknown_outcomes: number;
  webhook_health: {
    pending: number;
    failed_24h: number;
    dlq: number;
    /** Endpoints PayMesh disabled automatically (07 §7.2.3); absent from older servers. */
    disabled_endpoints?: number;
  };
  reconciliation_discrepancies: number;
}

// ---------------------------------------------------------------------------
// Developers / settings
// ---------------------------------------------------------------------------

export interface ApiKey {
  id: Id;
  object: 'api_key';
  name: string;
  kind: Open<'secret' | 'restricted' | 'publishable'>;
  environment: Environment;
  /** `expiring`: rolled, and still working until `revoked_at`. */
  status: Open<'active' | 'expiring' | 'expired' | 'revoked'>;
  scopes: string[];
  ip_allowlist: string[];
  prefix: string;
  secret?: string;
  expires_at?: Timestamp;
  last_used_at?: Timestamp;
  revoked_at?: Timestamp;
  created_at: Timestamp;
  /** Most the key may refund over any 24 hours, per currency, in minor units; null: no limit. */
  daily_refund_limit?: number | null;
}

export interface CreateApiKeyRequest {
  name: string;
  environment: Environment;
  kind?: 'secret' | 'restricted' | 'publishable';
  scopes: string[];
  ip_allowlist: string[];
  expires_at?: Timestamp;
  /** Minor units; omit for no limit (09 §9.3). */
  daily_refund_limit?: number;
}

/** Changes to a key (PATCH /v1/admin/api_keys/{id}); omitted fields stay as they are. */
export interface UpdateApiKeyRequest {
  name?: string;
  /** Minor units; null removes the limit. */
  daily_refund_limit?: number | null;
  /** Replaces the allowlist; [] allows any IP. */
  ip_allowlist?: string[];
}

export interface RequestLog {
  id: Id;
  method: string;
  path: string;
  status: number;
  request_id: string;
  api_key_id?: Id;
  actor?: string;
  duration_ms?: number;
  ip?: string;
  created_at: Timestamp;
}

export interface SandboxClock {
  now: Timestamp;
  offset_seconds?: number;
  [key: string]: unknown;
}

export interface User {
  id: Id;
  object: 'user';
  email: string;
  /** The member's name, when they gave one. */
  name?: string;
  role: Role;
  mfa_enabled: boolean;
  status: Open<'active' | 'invited' | 'disabled'>;
  created_at: Timestamp;
  /**
   * Most a support user may refund in any 24 hours (all their refunds in a currency added up), in minor units of
   * the account's default currency. Null when no
   * limit is set: a support user without a limit cannot refund at all. Ignored for every other role.
   */
  refund_limit?: number | null;
  /** One-time invitation link, returned only by the request that created the invitation, and only when the server does not e-mail it. */
  invite_url?: string;
  /** The server e-mailed the link to the invited address (invite_url is then left out). */
  invite_emailed?: boolean;
}

export interface Tenant {
  id: Id;
  object: 'tenant';
  name: string;
  parent_tenant_id?: Id;
  country: string;
  default_currency: string;
  timezone: string;
  api_version: string;
  settings: Record<string, unknown>;
  status: string;
  created_at: Timestamp;
}

export interface AuditEvent {
  seq: number;
  actor_type: string;
  actor_id: string;
  action: string;
  object_type?: string;
  object_id?: string;
  details: Record<string, unknown>;
  ip?: string;
  created_at: Timestamp;
}

/** POST /v1/admin/audit/verify (see report: response shape not pinned in notes). */
export interface AuditVerifyResult {
  valid: boolean;
  checked: number;
  first_invalid_seq?: number | null;
  message?: string;
}

export interface DataExport {
  id: Id;
  object: 'export';
  /** `['customer_data']` for a customer data export (POST /v1/customers/{id}/data_export). */
  objects: Open<'payments' | 'refunds' | 'attempts' | 'events' | 'disputes' | 'customers' | 'reconciliation_items' | 'invoices' | 'transfers' | 'transfer_entries' | 'customer_data'>[];
  /** `json` only for a customer data export. */
  format: Open<'csv' | 'jsonl' | 'json'>;
  from: Timestamp;
  to: Timestamp;
  /** `expired`: the file was deleted after expires_at; it cannot be downloaded any more. */
  status: Open<'queued' | 'running' | 'completed' | 'failed' | 'expired'>;
  row_count?: number;
  file_id?: Id;
  /** Personal data is in clear. */
  pii_included?: boolean;
  filters?: { connection_id?: string; status?: string; currency?: string; recipient_id?: Id; customer_id?: Id };
  failure_message?: string;
  livemode?: boolean;
  created_at: Timestamp;
  completed_at?: Timestamp;
  expires_at?: Timestamp;
}

/** GET /v1/admin/license (see report: shape not pinned in notes). */
export interface License {
  edition: Open<'community' | 'enterprise'>;
  status: Open<'valid' | 'expired' | 'invalid' | 'none'>;
  licensee?: string;
  expires_at?: Timestamp;
  features?: string[];
  [key: string]: unknown;
}

// ---------------------------------------------------------------------------
// Report schedules (/v1/admin/report_schedules)
// ---------------------------------------------------------------------------
export type ReportKind = Open<'summary' | 'export'>;
export type ReportFrequency = Open<'daily' | 'weekly' | 'monthly'>;
export type ReportExportObject = Open<'payments' | 'refunds' | 'attempts' | 'events' | 'disputes' | 'customers' | 'reconciliation_items' | 'invoices' | 'transfers' | 'transfer_entries'>;
export type ReportFormat = Open<'csv' | 'jsonl'>;

/** A report e-mailed to members of the account for the last day, week (Monday to Sunday) or month, in the account's time zone. */
export interface ReportSchedule {
  id: Id;
  object: 'report_schedule';
  name: string;
  /** `summary`: sales, refunds, disputes, customers, payment methods and failures. `export`: a file, downloaded in the dashboard. */
  kind: ReportKind;
  frequency: ReportFrequency;
  /** Weekly only. 1 is Monday, 7 Sunday. */
  weekday?: number;
  /** Monthly only, 1 to 28. */
  month_day?: number;
  /** The hour it is sent, 0 to 23, in the account's time zone. */
  hour: number;
  /** Summary only. Absent: the account's currency. */
  currency?: string;
  /** Export only. */
  objects?: ReportExportObject[];
  /** Export only. */
  format?: ReportFormat;
  /** User ids of members of the account, 1 to 20. */
  recipients: Id[];
  status: Open<'active' | 'paused'>;
  /** Null while paused. */
  next_run_at: Timestamp | null;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

/** POST /v1/admin/report_schedules. */
export interface ReportScheduleCreateRequest {
  name: string;
  kind: ReportKind;
  frequency: ReportFrequency;
  weekday?: number;
  month_day?: number;
  hour?: number;
  currency?: string;
  objects?: ReportExportObject[];
  format?: ReportFormat;
  recipients: Id[];
}

/** PATCH /v1/admin/report_schedules/{id}: absent fields are kept; the kind never changes. A new frequency needs its weekday or month_day. */
export interface ReportScheduleUpdateRequest {
  name?: string;
  frequency?: ReportFrequency;
  weekday?: number;
  month_day?: number;
  hour?: number;
  /** Summary only. An empty text goes back to the account's currency. */
  currency?: string;
  objects?: ReportExportObject[];
  format?: ReportFormat;
  recipients?: Id[];
  status?: Open<'active' | 'paused'>;
}

/** GET /v1/admin/report_recipients: an active member of the account who may receive a kind of report. */
export interface ReportRecipient {
  id: Id;
  object: 'report_recipient';
  name?: string;
  email: string;
  role: Role;
}

/** One report of a schedule, for the period [period_from, period_to). */
export interface ReportRun {
  id: Id;
  object: 'report_run';
  schedule_id: Id;
  period_from: Timestamp;
  period_to: Timestamp;
  /** Sent with "Send now", besides the schedule. */
  manual: boolean;
  status: Open<'pending' | 'sent' | 'failed'>;
  /** Export reports only. */
  export_id?: Id;
  /** How many members it was e-mailed to. */
  recipients: number;
  /** Why it was not sent. */
  error?: string;
  created_at: Timestamp;
  sent_at: Timestamp | null;
}

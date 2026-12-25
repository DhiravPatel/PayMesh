/**
 * Typed models for PayMesh API objects (04, 07 §7.2.1 and docs/dev/IMPLEMENTATION_NOTES.md §6).
 *
 * - Field names are the wire names (`snake_case`).
 * - Enums are open: `Loose<"a" | "b">` accepts any string so new server values never break
 *   compilation or runtime code (04 §4.1 "Clients MUST handle unknown enum values").
 * - Unknown response fields are preserved at runtime (objects are the parsed JSON).
 */

/** An open string enum: known literals for autocompletion, any other string tolerated. */
export type Loose<T extends string> = T | (string & {});

/** Metadata: ≤ 50 keys, string values ≤ 500 chars. */
export type Metadata = Record<string, string>;

/** RFC 3339 timestamp string (UTC, millisecond precision). */
export type Timestamp = string;

/** Range filter for list endpoints, encoded as `field[gte]=...`. */
export interface RangeFilter<T = string | number> {
  gt?: T;
  gte?: T;
  lt?: T;
  lte?: T;
}

// ---------------------------------------------------------------------------------------------
// Enums
// ---------------------------------------------------------------------------------------------

export type PaymentStatus = Loose<
  | "created"
  | "requires_review"
  | "requires_customer_action"
  | "processing"
  | "authorized"
  | "succeeded"
  | "failed"
  | "cancelled"
  | "expired"
>;
export type AttemptStatus = Loose<
  | "initialized"
  | "request_sent"
  | "requires_action"
  | "processing"
  | "authorized"
  | "succeeded"
  | "failed"
  | "cancelled"
  | "expired"
  | "unknown"
>;
export type PaymentMethodType = Loose<
  "upi" | "card" | "netbanking" | "wallet" | "emi" | "bnpl" | "bank_transfer" | "paylater" | "international_apm"
>;
export type CaptureMethod = Loose<"automatic" | "manual">;
export type RefundStatusSummary = Loose<"none" | "partial" | "full">;
export type ReachedProvider = Loose<"no" | "yes" | "maybe">;
export type FailureCategory = Loose<
  | "declined"
  | "customer_abandoned"
  | "authentication_failed"
  | "provider_error"
  | "configuration_error"
  | "risk_rejected"
  | "expired"
  | "not_found_at_provider"
>;
export type UPIFlow = Loose<"intent" | "qr" | "collect">;
export type NextActionType = Loose<
  "redirect" | "upi_intent" | "upi_qr" | "upi_collect_pending" | "sdk_handoff" | "display_bank_transfer" | "await_otp"
>;
export type CancellationReason = Loose<"requested_by_customer" | "duplicate" | "fraudulent" | "abandoned">;
export type RefundStatus = Loose<"pending" | "processing" | "succeeded" | "failed" | "unknown" | "cancelled">;
export type RefundReason = Loose<"requested_by_customer" | "duplicate" | "fraudulent" | "order_cancelled" | "other">;
export type RefundSpeed = Loose<"normal" | "instant">;
export type RefundOrigin = Loose<"merchant" | "provider_auto" | "duplicate_auto">;
export type CheckoutSessionStatus = Loose<"open" | "complete" | "expired" | "cancelled">;
export type MandateStatus = Loose<
  "created" | "requires_customer_action" | "pending_confirmation" | "active" | "paused" | "revoked" | "expired" | "failed"
>;
export type MandateFrequency = Loose<"monthly" | "weekly" | "daily" | "yearly" | "as_presented">;
export type MandateAmountRule = Loose<"max" | "fixed">;
export type DisputeStatus = Loose<
  "needs_response" | "under_review" | "won" | "lost" | "accepted" | "warning_needs_response" | "warning_closed"
>;
export type Environment = Loose<"test" | "live">;
export type ConnectionStatus = Loose<"active" | "disabled_for_new_payments" | "disabled">;
export type BreakerState = Loose<"closed" | "half_open" | "open" | "forced_open" | "forced_closed" | "degraded">;
export type HealthOverrideState = Loose<"forced_open" | "forced_closed" | "auto">;
export type AdapterMaturity = Loose<"experimental" | "beta" | "stable" | "deprecated">;
export type WebhookEndpointStatus = Loose<"active" | "paused" | "disabled">;
export type WebhookDeliveryStatus = Loose<"pending" | "succeeded" | "failed" | "dead">;
export type ApiKeyKind = Loose<"secret" | "restricted" | "publishable">;
export type ReconciliationSource = Loose<"provider_api" | "file">;
/**
 * Who started a reconciliation run: on request, the daily schedule, or a report the provider
 * announced and PayMesh downloaded and imported.
 */
export type ReconciliationRunOrigin = Loose<"manual" | "scheduled" | "provider_report">;
export type JobStatus = Loose<"queued" | "running" | "completed" | "failed">;
export type TimelineEntryKind = Loose<
  | "routing"
  | "attempt"
  | "observation"
  | "failover"
  | "inquiry"
  | "event"
  | "webhook_delivery"
  | "inbound_webhook"
  | "refund"
>;
export type EventType = Loose<
  | "payment.created"
  | "payment.requires_review"
  | "payment.requires_action"
  | "payment.processing"
  | "payment.authorized"
  | "payment.succeeded"
  | "payment.failed"
  | "payment.attempt_failed"
  | "payment.cancelled"
  | "payment.expired"
  | "payment.capture_failed"
  | "payment.duplicate_detected"
  | "refund.created"
  | "refund.processing"
  | "refund.succeeded"
  | "refund.failed"
  | "refund.reversed"
  | "mandate.requires_action"
  | "mandate.active"
  | "mandate.paused"
  | "mandate.revoked"
  | "mandate.expired"
  | "mandate.failed"
  | "subscription.created"
  | "subscription.active"
  | "subscription.past_due"
  | "subscription.unpaid"
  | "subscription.paused"
  | "subscription.cancelled"
  | "subscription.completed"
  | "subscription.updated"
  | "subscription_charge.paid"
  | "subscription_charge.failed"
  | "subscription_charge.duplicate_payment"
  | "invoice.issued"
  | "credit_note.issued"
  | "dispute.created"
  | "dispute.updated"
  | "dispute.closed"
  | "dispute.evidence_due_soon"
  | "checkout_session.completed"
  | "checkout_session.expired"
  | "payment_link.paid"
  | "payment_link.completed"
  | "payment_link.expired"
  | "payment_page_order.paid"
  | "batch.completed"
  | "qr_code.created"
  | "qr_code.closed"
  | "virtual_account.created"
  | "virtual_account.closed"
  | "transfer.processed"
  | "transfer.failed"
  | "transfer.reversed"
  | "transfer_plan.failed"
  | "refund_transfer_reversal.failed"
  | "payment_method.attached"
  | "payment_method.detached"
  | "customer.updated"
  | "connection.health_changed"
  | "connection.credentials_invalid"
  | "reconciliation.completed"
  | "reconciliation.discrepancy_detected"
  | "settlement.reported"
>;

// ---------------------------------------------------------------------------------------------
// Shared value objects
// ---------------------------------------------------------------------------------------------

export interface Address {
  line1?: string;
  line2?: string;
  city?: string;
  state?: string;
  postal_code?: string;
  country?: string;
}

/** Payment method object (04 §4.3.2). Exactly one sub-object matching `type` is expected. */
export interface PaymentMethod {
  type: PaymentMethodType;
  upi?: { flow?: UPIFlow; vpa?: string; payer_vpa_masked?: string; [k: string]: unknown };
  card?: {
    token?: string;
    network_preference?: string;
    installments?: number | null;
    provider_hosted?: boolean;
    [k: string]: unknown;
  };
  netbanking?: { bank_code?: string; [k: string]: unknown };
  wallet?: { provider?: Loose<"paytm" | "phonepe" | "amazonpay" | "mobikwik" | "apple_pay" | "google_pay" | "paypal">; [k: string]: unknown };
  emi?: { kind?: Loose<"card" | "cardless">; tenure_months?: number; bank_code?: string; [k: string]: unknown };
  bnpl?: { provider?: Loose<"simpl" | "lazypay" | "klarna" | "afterpay">; [k: string]: unknown };
  bank_transfer?: { kind?: Loose<"virtual_account" | "sepa" | "ach">; [k: string]: unknown };
  /** Provider-reported masked method details (responses only). */
  details?: PaymentMethodReportedDetails;
  [k: string]: unknown;
}

/**
 * Provider-reported, masked method details on a payment (never a full card number or VPA). Fields the
 * provider does not report are absent; the flat fields repeat the nested ones.
 */
export interface PaymentMethodReportedDetails {
  /** A credit to a virtual account. The payer's name and full account number are not kept. */
  bank_transfer?: {
    mode?: BankTransferMode;
    payer_account_last4?: string;
    payer_ifsc?: string;
    [k: string]: unknown;
  };
  /** Same as `bank_transfer.mode`. */
  transfer_mode?: string;
  /** Same as `bank_transfer.payer_account_last4`. */
  payer_account_last4?: string;
  /** Same as `bank_transfer.payer_ifsc`. */
  payer_ifsc?: string;
  [k: string]: unknown;
}

/** What the client must do next (03 §3.8). The member named after `type` holds the fields. */
export interface NextAction {
  type: NextActionType;
  redirect?: { url: string; method?: Loose<"GET" | "POST">; form_fields?: Record<string, string> };
  upi_intent?: { intent_url: string; app_specific_urls?: Record<string, string> };
  upi_qr?: { qr_payload: string; qr_image_url?: string; expires_at?: Timestamp };
  upi_collect_pending?: { vpa_masked?: string; expires_at?: Timestamp };
  sdk_handoff?: { provider: string; client_payload?: unknown; sdk_min_version?: string };
  display_bank_transfer?: {
    account_number?: string;
    ifsc?: string;
    routing?: string;
    reference?: string;
    expires_at?: Timestamp;
    [k: string]: unknown;
  };
  await_otp?: { otp_length?: number; resend_after?: number };
  [k: string]: unknown;
}

export interface CustomerInput {
  id?: string;
  name?: string;
  email?: string;
  phone?: string;
  reference?: string;
}

export interface BrowserInfo {
  ip?: string;
  user_agent?: string;
  accept_header?: string;
  language?: string;
  screen_width?: number;
  screen_height?: number;
  screen_color_depth?: number;
  [k: string]: unknown;
}

export interface RoutingOverride {
  connection_id?: string;
  policy_id?: string;
  exclude?: string[];
}

// ---------------------------------------------------------------------------------------------
// Payments
// ---------------------------------------------------------------------------------------------

export interface PaymentAttempt {
  id: string;
  object: "payment_attempt";
  sequence: number;
  provider: string;
  connection_id: string;
  status: AttemptStatus;
  reached_provider: ReachedProvider;
  reached_customer?: boolean | string;
  failure_code?: string;
  failure_category?: FailureCategory;
  failover_reason?: string;
  /** PayMesh asked the provider to run 3-D Secure on this attempt. */
  three_ds_requested?: boolean;
  /** Set on a same-connection re-attempt that is not a failover (`authentication_required`). */
  reattempt_reason?: string;
  provider_payment_id?: string;
  provider_order_id?: string;
  /** This attempt took the money after another one had. */
  duplicate_capture?: boolean;
  /** Further charges of the same provider order. */
  duplicate_provider_payment_ids?: string[];
  provider_reference?: string;
  rrn?: string;
  utr?: string;
  arn?: string;
  created_at: Timestamp;
  request_sent_at?: Timestamp;
  completed_at?: Timestamp;
}

export interface Payment {
  id: string;
  object: "payment";
  order_id: string;
  amount: number;
  currency: string;
  status: PaymentStatus;
  outcome_uncertain: boolean;
  payment_method?: PaymentMethod;
  capture_method: CaptureMethod;
  /** Informational only; do not branch business logic on it. */
  provider?: string;
  connection_id?: string;
  next_action?: NextAction;
  /** PayMesh-hosted page that handles any `next_action` (13 §13.4). */
  /** The customer's receipt page, once the payment has succeeded. */
  receipt_url?: string;
  checkout_url?: string;
  amount_capturable: number;
  amount_captured: number;
  amount_refunded: number;
  amount_refund_pending: number;
  refund_status: RefundStatusSummary;
  late_success: boolean;
  /** The provider took back a capture, so the money did not arrive. */
  capture_failed?: boolean;
  duplicate_detected?: boolean;
  failure_code?: string;
  failure_message?: string;
  customer_id?: string;
  mandate_id?: string;
  checkout_session_id?: string;
  /** The UPI QR code the customer paid with; the customer started the payment. */
  qr_code_id?: string;
  /** The virtual account the customer paid into (bank transfer or UPI); the customer started the payment. */
  virtual_account_id?: string;
  description?: string;
  return_url?: string;
  expires_at?: Timestamp;
  created_at: Timestamp;
  updated_at: Timestamp;
  livemode: boolean;
  metadata: Metadata;
  simulated?: boolean;
  /** Present with `expand: ["attempts"]`. */
  attempts?: PaymentAttempt[];
  /** Present with `expand: ["refunds"]`. */
  refunds?: Refund[];
}

export interface PaymentCreateParams {
  amount: number;
  currency: string;
  order_id: string;
  /** Shorthand (`"upi"`) or full object. Omit for a checkout-session flow. */
  payment_method?: PaymentMethodType | PaymentMethod;
  capture_method?: CaptureMethod;
  customer?: CustomerInput;
  description?: string;
  return_url?: string;
  cancel_url?: string;
  confirm?: boolean;
  routing?: RoutingOverride;
  expires_in?: number;
  statement_descriptor?: string;
  billing_address?: Address;
  shipping_address?: Address;
  browser_info?: BrowserInfo;
  mandate?: Record<string, unknown>;
  setup_future_usage?: Loose<"on_session" | "off_session">;
  /** Charge a saved method while the customer is not there. */
  off_session?: boolean;
  metadata?: Metadata;
  /**
   * A split plan (1 to 10 items): PayMesh makes these transfers once the payment is captured. The
   * payment is then captured at the recipients' connection.
   */
  transfers?: TransferPlanItem[];
}

export interface ExpandParams {
  expand?: string[];
}

export interface PaymentListParams {
  limit?: number;
  starting_after?: string;
  status?: PaymentStatus;
  order_id?: string;
  customer_id?: string;
  provider?: string;
  connection_id?: string;
  payment_method_type?: PaymentMethodType;
  payment_link_id?: string;
  /** Payments made with this UPI QR code. */
  qr_code_id?: string;
  /** Credits to this virtual account. */
  virtual_account_id?: string;
  currency?: string;
  created?: RangeFilter<string>;
  amount?: RangeFilter<number>;
  outcome_uncertain?: boolean;
  expand?: string[];
}

export interface PaymentConfirmParams {
  payment_method?: PaymentMethodType | PaymentMethod;
  return_url?: string;
  browser_info?: BrowserInfo;
}

export interface PaymentCaptureParams {
  /** Defaults to the full authorised amount. */
  amount?: number;
}

export interface PaymentCancelParams {
  reason?: CancellationReason;
}

export interface PaymentReviewParams {
  decision: Loose<"approve" | "reject">;
}

export interface TimelineEntry {
  at: Timestamp;
  kind: TimelineEntryKind;
  attempt_id?: string;
  message: string;
  details: Record<string, unknown>;
}

export interface PaymentTimeline {
  payment_id: string;
  entries: TimelineEntry[];
}

// ---------------------------------------------------------------------------------------------
// Checkout sessions
// ---------------------------------------------------------------------------------------------

export interface CheckoutUI {
  mode?: Loose<"hosted" | "embedded">;
  locale?: string;
  theme?: { primary_color?: string; [k: string]: unknown };
}

export interface CheckoutSession {
  id: string;
  object: "checkout_session";
  status: CheckoutSessionStatus;
  amount: number;
  currency: string;
  order_id: string;
  allowed_methods: PaymentMethodType[];
  method_order: PaymentMethodType[];
  /** Hosted checkout page. */
  url: string;
  /** Only in the create response; pass to checkout.js for embedded mode. */
  client_secret?: string;
  payment_id?: string;
  /** The payment link that opened the session. */
  payment_link_id?: string;
  /** The payment page that opened the session. */
  payment_page_id?: string;
  return_url: string;
  ui: CheckoutUI;
  expires_at: Timestamp;
  created_at: Timestamp;
  livemode: boolean;
  metadata?: Metadata;
  /** The session's split plan, passed to its payment. */
  transfers?: TransferPlanItem[];
}

export interface CheckoutSessionCreateParams {
  amount: number;
  currency: string;
  order_id: string;
  allowed_methods?: PaymentMethodType[];
  method_order?: PaymentMethodType[];
  customer?: CustomerInput;
  return_url: string;
  ui?: CheckoutUI;
  expires_in?: number;
  metadata?: Metadata;
  /** A split plan (1 to 10 items) for the session's payment. */
  transfers?: TransferPlanItem[];
}

// ---------------------------------------------------------------------------------------------
// Refunds
// ---------------------------------------------------------------------------------------------

export interface Refund {
  id: string;
  object: "refund";
  payment_id: string;
  amount: number;
  currency: string;
  status: RefundStatus;
  provider?: string;
  provider_refund_id?: string;
  /** Set when the refund returns a duplicate charge. */
  provider_payment_id?: string;
  speed_requested?: RefundSpeed;
  speed_processed?: RefundSpeed;
  arn?: string | null;
  rrn?: string;
  utr?: string;
  reason?: RefundReason;
  refund_reference?: string;
  failure_code?: string;
  origin: RefundOrigin;
  metadata: Metadata;
  created_at: Timestamp;
  updated_at: Timestamp;
  livemode?: boolean;
}

export interface RefundCreateParams {
  payment_id: string;
  /** Refund this duplicate charge instead of the payment itself. */
  provider_payment_id?: string;
  /** Default: remaining refundable amount. */
  amount?: number;
  reason?: RefundReason;
  speed?: RefundSpeed;
  refund_reference?: string;
  metadata?: Metadata;
  /**
   * Take the payment's transfers back in proportion to this refund once it has succeeded (each
   * transfer's amount × refund ÷ captured, rounded down; all that is left of them when it completes the
   * payment's refunds and every one asked for it). Needs `payments:write` as well as `refunds:write`, and a payment with transfers
   * left to reverse; not for a duplicate charge. Follow it with `refunds.transferReversal(id)`.
   */
  reverse_transfers?: boolean;
}

export interface RefundListParams {
  limit?: number;
  starting_after?: string;
  payment_id?: string;
  status?: RefundStatus;
  created?: RangeFilter<string>;
}

// ---------------------------------------------------------------------------------------------
// Customers and saved payment methods
// ---------------------------------------------------------------------------------------------

export interface Customer {
  id: string;
  object: "customer";
  reference?: string;
  name?: string;
  email?: string;
  phone?: string;
  /** Tax number for invoices (in India the GSTIN). Masked unless `expand: ["customer_pii"]`. */
  tax_id?: string;
  /** Address for invoices; only `state` and `country` unless `expand: ["customer_pii"]`. */
  address?: Address;
  metadata: Metadata;
  anonymised: boolean;
  created_at: Timestamp;
  livemode?: boolean;
}

export interface CustomerCreateParams {
  name?: string;
  email?: string;
  phone?: string;
  tax_id?: string;
  /** For invoices. An empty object removes it. */
  address?: Address;
  reference?: string;
  metadata?: Metadata;
}

export type CustomerUpdateParams = CustomerCreateParams;

export interface CustomerListParams {
  limit?: number;
  starting_after?: string;
  email?: string;
  reference?: string;
  created?: RangeFilter<string>;
  expand?: string[];
}

export interface PaymentMethodToken {
  id: string;
  object?: string;
  type: PaymentMethodType;
  card?: { brand?: string; last4?: string; exp_month?: number; exp_year?: number; issuer_country?: string };
  [method: string]: unknown;
  connection_id: string;
  provider_token_kind: Loose<"provider_token" | "network_token">;
  portable: boolean;
  customer_id?: string;
  /** `detached` only in the `payment_method.detached` event: the method can no longer be used. */
  status?: Loose<"active" | "detached">;
  livemode?: boolean;
  created_at?: Timestamp;
}

// ---------------------------------------------------------------------------------------------
// Exports
// ---------------------------------------------------------------------------------------------

export type ExportObject = Loose<
  | "payments"
  | "refunds"
  | "attempts"
  | "events"
  | "disputes"
  | "customers"
  | "reconciliation_items"
  | "invoices"
  | "transfers"
  | "transfer_entries"
  | "customer_data"
>;

/** A data export (`exp_`). Download its file with `GET /v1/admin/exports/{id}/download` once `completed`. */
export interface Export {
  id: string;
  object: "export";
  /** `["customer_data"]` for a customer data export (`customers.exportData`). */
  objects: ExportObject[];
  /** `json` only for a customer data export. */
  format: Loose<"csv" | "jsonl" | "json">;
  from: Timestamp;
  to: Timestamp;
  status: Loose<"queued" | "running" | "completed" | "failed">;
  row_count?: number;
  file_id?: string;
  /** Personal data is unmasked: the caller had `customers:read_pii`. */
  pii_included?: boolean;
  filters?: { connection_id?: string; status?: string; currency?: string; recipient_id?: string; customer_id?: string };
  failure_message?: string;
  livemode?: boolean;
  created_at: Timestamp;
  completed_at?: Timestamp;
  expires_at?: Timestamp;
}

// ---------------------------------------------------------------------------------------------
// Customer portal
// ---------------------------------------------------------------------------------------------

/** A link to one customer's portal (`cps_`): subscriptions, payments, invoices, saved methods. */
export interface CustomerPortalSession {
  id: string;
  object: "customer_portal_session";
  customer_id: string;
  /** The link with its secret; only in the create response (only a hash is stored). */
  url?: string;
  return_url?: string;
  expires_at: Timestamp;
  revoked_at: Timestamp | null;
  /** `open` while the link works. */
  status?: Loose<"open" | "expired" | "revoked">;
  /** The customer can change their details on the page. */
  allow_details_update?: boolean;
  last_used_at?: Timestamp | null;
  livemode: boolean;
  created_at: Timestamp;
}

export interface CustomerPortalSessionListParams {
  limit?: number;
  starting_after?: string;
  /** `cus_` ID (required). */
  customer: string;
  /** `open`: only the links that still work. */
  status?: "open";
}

export interface CustomerPortalSessionCreateParams {
  /** `cus_` ID. */
  customer: string;
  /** Where the page's "Return" button leads; https, on one of the account's `return_url_domains` when that list is set. */
  return_url?: string;
  /** Seconds the link works: 300 to 86400 (default 3600). */
  expires_in?: number;
  /** Let the customer change their name, e-mail, phone, tax number and address on the page. Leave it off when the e-mail is how your app signs them in. */
  allow_details_update?: boolean;
}

// ---------------------------------------------------------------------------------------------
// Payment links
// ---------------------------------------------------------------------------------------------

export type PaymentLinkStatus = Loose<"active" | "inactive" | "expired" | "completed">;

/** `customer_choice`: the customer chooses the amount and `amount` is the suggestion. */
export type PaymentLinkAmountType = Loose<"fixed" | "customer_choice">;

/** Contacts of a payment link. Returned masked; a live link is e-mailed to `email`, `phone` is only stored. */
export interface PaymentLinkCustomerNotify {
  email?: string;
  phone?: string;
}

export interface PaymentLink {
  id: string;
  object: "payment_link";
  url: string;
  amount: number;
  currency: string;
  description?: string;
  /** `completed` once `max_uses` payments succeeded, or a link paid in parts is paid in full. */
  status?: PaymentLinkStatus;
  active?: boolean;
  max_uses?: number | null;
  uses?: number;
  /** Same as `uses`. */
  use_count?: number;
  /** Masked copy. */
  customer_notify?: PaymentLinkCustomerNotify | null;
  /** When the link was last e-mailed to the customer. */
  emailed_at?: Timestamp | null;
  expires_at?: Timestamp | null;
  /** A QR code of `url` as an SVG image; only with `expand: ["qr_code"]`. */
  qr_code?: string;
  allowed_methods?: PaymentMethodType[];
  return_url?: string;
  created_at: Timestamp;
  livemode?: boolean;
  metadata?: Metadata;
  /** Your own reference, such as an invoice number; unique among your links in the environment. */
  reference?: string;
  /** The customer chooses how much to pay, until `amount` is paid. */
  accept_partial?: boolean;
  min_partial_amount?: number;
  /** What the link's successful payments add up to, refunds not deducted. */
  amount_paid?: number;
  /** Links paid in parts only: `amount` less `amount_paid`, at least 0. */
  amount_due?: number;
  /** Days after creation on which an unpaid live link is e-mailed again. */
  reminder_days?: number[];
  /** E-mail an unpaid live link again a day before `expires_at`. */
  remind_before_expiry?: boolean;
  /** When the next reminder is due; `null` when none is left. */
  next_reminder_at?: Timestamp | null;
  reminders_sent?: number;
  /** `customer_choice`: the customer chooses the amount; `amount` is the suggestion. */
  amount_type?: PaymentLinkAmountType;
  /** customer_choice only: the least the customer may pay. */
  min_amount?: number;
  /** customer_choice only: the most the customer may pay. */
  max_amount?: number;
  /** customer_choice only: amounts offered as buttons on the page, smallest first. */
  presets?: number[];
  /** The link's split plan, passed to every payment made with it. */
  transfers?: TransferPlanItem[];
}

export interface PaymentLinkCreateParams {
  amount: number;
  currency: string;
  description?: string;
  expires_at?: Timestamp;
  /** Not with `accept_partial`. */
  max_uses?: number;
  customer_notify?: PaymentLinkCustomerNotify;
  allowed_methods?: PaymentMethodType[];
  /** Must be on one of the account's `return_url_domains` when that list is set. */
  return_url?: string;
  metadata?: Metadata;
  /** 1–64 printable characters without spaces; unique among your links in this environment. */
  reference?: string;
  /** Let the customer pay in parts, choosing each amount, until `amount` is paid. Not with `max_uses`. */
  accept_partial?: boolean;
  /** The least one part may be, except the last. Needs `accept_partial`; at most `amount`. */
  min_partial_amount?: number;
  /** Up to 3 days (1–60) after creation on which an unpaid live link is e-mailed again. Needs `customer_notify.email`. */
  reminder_days?: number[];
  /** E-mail an unpaid live link again a day before `expires_at`. Needs `expires_at` and `customer_notify.email`. */
  remind_before_expiry?: boolean;
  /**
   * `customer_choice` lets the customer choose the amount (donations, tips, fees): `amount` is then
   * the suggested amount and must lie within the bounds. Not with `accept_partial`. Default `fixed`.
   */
  amount_type?: PaymentLinkAmountType;
  /** customer_choice only. The least the customer may pay. */
  min_amount?: number;
  /** customer_choice only. The most the customer may pay. */
  max_amount?: number;
  /** customer_choice only. Up to four amounts offered as buttons, within the bounds. */
  presets?: number[];
  /**
   * A split plan (1 to 10 items), passed to every payment made with the link. Links whose amount
   * varies (`accept_partial`, `customer_choice`) take percentages only.
   */
  transfers?: TransferPlanItem[];
}

/**
 * Changes a link that is not `completed`. Absent fields are kept; `null` clears the field.
 * The amount, currency, methods and `return_url` never change.
 */
export interface PaymentLinkUpdateParams {
  description?: string;
  /** A later time takes an `expired` link back; `null` removes the expiry. */
  expires_at?: Timestamp | null;
  /** More than the uses so far. Not for links paid in parts. */
  max_uses?: number | null;
  metadata?: Metadata;
  /** Replaces the contacts. The link is not e-mailed to a new address until you `send` it. */
  customer_notify?: PaymentLinkCustomerNotify | null;
  reference?: string | null;
  min_partial_amount?: number | null;
  reminder_days?: number[] | null;
  remind_before_expiry?: boolean;
  /** customer_choice links only; the suggested amount must stay within the bounds. */
  min_amount?: number | null;
  max_amount?: number | null;
  /** Up to four amounts within the bounds. */
  presets?: number[] | null;
  /** Replaces the split plan for customers who continue to the payment from now on; `null` ends it. */
  transfers?: TransferPlanItem[] | null;
}

export interface PaymentLinkListParams {
  limit?: number;
  starting_after?: string;
  /** A link past its `expires_at` counts as `expired` at once. */
  status?: PaymentLinkStatus;
  reference?: string;
  /** Only links paid in parts (`true`) or only the others (`false`). */
  accept_partial?: boolean;
  /** `gte` and `lt` are supported. */
  created?: RangeFilter<string>;
}

// ---------------------------------------------------------------------------------------------
// Payment pages
// ---------------------------------------------------------------------------------------------

export type PaymentPageStatus = Loose<"active" | "inactive" | "expired">;

/** `customer_choice`: the customer types the amount and `amount` is the suggestion. */
export type PaymentPageItemAmountType = Loose<"fixed" | "customer_choice">;

export type PaymentPageCustomerField = Loose<"required" | "optional" | "off">;

export type PaymentPageFieldType = Loose<"text" | "textarea" | "number" | "date" | "select" | "checkbox">;

/** Which contact details the page asks for. One left out is `off`. */
export interface PaymentPageCustomerFields {
  name?: PaymentPageCustomerField;
  email?: PaymentPageCustomerField;
  phone?: PaymentPageCustomerField;
}

/** One of your own questions on the page. */
export interface PaymentPageField {
  /** Lower-case letters, digits and underscores, starting with a letter. */
  key: string;
  /** The question shown to the customer. */
  label: string;
  /** Default `text`. */
  type?: PaymentPageFieldType;
  required?: boolean;
  /** The choices of a `select`. */
  options?: string[];
}

/** Something to pay for on a payment page. */
export interface PaymentPageItem {
  id: string;
  name: string;
  description?: string;
  amount_type: PaymentPageItemAmountType;
  amount: number;
  /** customer_choice only. */
  min_amount?: number;
  /** customer_choice only. */
  max_amount?: number;
  /** Every order has at least one. */
  required: boolean;
  /** How many one order may have. */
  max_quantity: number;
  /** How many can be sold in all; `null` for no limit. */
  stock: number | null;
  sold: number;
  /** The item's own split plan; without one the page's applies. */
  transfers?: TransferPlanItem[];
}

/** An item of a new or changed page. Do not send `sold`. */
export interface PaymentPageItemInput {
  /** Updates only: the item to keep. One without an `id` is new. */
  id?: string;
  name: string;
  description?: string;
  /** Default `fixed`. */
  amount_type?: PaymentPageItemAmountType;
  amount: number;
  /** customer_choice only. The least the customer may pay. */
  min_amount?: number;
  /** customer_choice only. The most the customer may pay. */
  max_amount?: number;
  /** Every order must have at least one. Always so for a page's only item. */
  required?: boolean;
  /** How many one order may have: 1–100, default 1. */
  max_quantity?: number;
  /** How many can be sold in all, including those already sold; `null` for no limit. */
  stock?: number | null;
  /**
   * Splits what is paid for this item, by `percent` only, in place of the page's `transfers`. On an update, an
   * item sent without them keeps its plan, and `null` ends it.
   */
  transfers?: TransferPlanItem[] | null;
}

/** A public page with one or more things to pay for. Each order on it is a `PaymentPageOrder`. */
export interface PaymentPage {
  id: string;
  object: "payment_page";
  /** The public address to share. */
  url: string;
  slug: string;
  status: PaymentPageStatus;
  title: string;
  description?: string;
  currency: string;
  items: PaymentPageItem[];
  customer_fields: PaymentPageCustomerFields;
  /** Your own questions. */
  fields: PaymentPageField[];
  button_text?: string;
  /** Shown after the payment. */
  success_message?: string;
  /** `#RRGGBB`. */
  theme_color?: string;
  /** The page asks for a discount code: one of the account's coupons whose `applies_to` lists `payment_pages`. */
  allow_coupons?: boolean;
  allowed_methods?: PaymentMethodType[];
  return_url?: string;
  metadata?: Metadata;
  expires_at?: Timestamp | null;
  orders_paid: number;
  /** What paid orders add up to, refunds not deducted. */
  amount_paid: number;
  /** Splits every order's payment; absent when there is no plan. */
  transfers?: TransferPlanItem[];
  /** A QR code of `url` as an SVG image; only with `expand: ["qr_code"]` on one page. */
  qr_code?: string;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

export interface PaymentPageCreateParams {
  title: string;
  /** Plain text; each line is a paragraph. */
  description?: string;
  /** The end of the page's address, `/page/{slug}`; a random one without it. */
  slug?: string;
  currency: string;
  /** 1–20 items. */
  items: PaymentPageItemInput[];
  /** Without it the page asks for a name and an e-mail address, and optionally a phone number. */
  customer_fields?: PaymentPageCustomerFields;
  /** Up to 10 of your own questions. */
  fields?: PaymentPageField[];
  /** Default `Continue to payment`. */
  button_text?: string;
  /** Shown after the payment. */
  success_message?: string;
  /** `#RRGGBB`. */
  theme_color?: string;
  /** Ask for a discount code: the account's coupons whose `applies_to` lists `payment_pages`. */
  allow_coupons?: boolean;
  allowed_methods?: PaymentMethodType[];
  /** Must be on one of the account's `return_url_domains` when that list is set. */
  return_url?: string;
  metadata?: Metadata;
  /** After this the page takes no payments. */
  expires_at?: Timestamp;
  /** Splits every order's payment once it is captured. Percentages only. */
  transfers?: TransferPlanItem[];
}

/**
 * Absent fields are kept; an empty text clears an optional one and `null` clears `expires_at` or `transfers`.
 * The currency never changes.
 */
export interface PaymentPageUpdateParams {
  title?: string;
  description?: string;
  slug?: string;
  /**
   * Replaces the whole list: an item sent with its `id` keeps its sales, one without is new, and
   * one left out is no longer offered.
   */
  items?: PaymentPageItemInput[];
  /** Replaces all three. */
  customer_fields?: PaymentPageCustomerFields;
  /** Replaces the whole list; `[]` removes every question. */
  fields?: PaymentPageField[];
  button_text?: string;
  success_message?: string;
  theme_color?: string;
  /** `false` stops asking for a discount code. */
  allow_coupons?: boolean;
  /** `[]` allows every method. */
  allowed_methods?: PaymentMethodType[];
  return_url?: string;
  metadata?: Metadata;
  expires_at?: Timestamp | null;
  /** Replaces the split plan for orders that continue to the payment from now on; `null` ends it. */
  transfers?: TransferPlanItem[] | null;
}

export interface PaymentPageListParams {
  limit?: number;
  starting_after?: string;
  status?: PaymentPageStatus;
}

/** The customer of an `open` order may still be paying, or may have left without paying. */
export type PaymentPageOrderStatus = Loose<"open" | "paid">;

/** What was ordered of one item, as it was then. */
export interface PaymentPageOrderLine {
  item_id: string;
  name: string;
  unit_amount: number;
  quantity: number;
  amount: number;
  /** How many of `quantity` were put back into the item's stock. */
  restocked: number;
}

/** What a discount code took off an order. The order's `amount` is after it. */
export interface PaymentPageOrderDiscount {
  coupon_id: string;
  /** The code the customer typed, in capitals. */
  code: string;
  amount: number;
}

export interface PaymentPageOrderCustomer {
  name?: string;
  email?: string;
  phone?: string;
}

/** A customer's answer to one of your questions. */
export interface PaymentPageAnswer {
  key: string;
  label: string;
  value: string;
}

/** What one customer ordered on a payment page. */
export interface PaymentPageOrder {
  id: string;
  object: "payment_page_order";
  payment_page_id: string;
  checkout_session_id: string;
  /** The payment that paid it. */
  payment_id?: string;
  status: PaymentPageOrderStatus;
  /** After `discount`. */
  amount: number;
  currency: string;
  lines: PaymentPageOrderLine[];
  /** Only when the customer used a discount code. */
  discount?: PaymentPageOrderDiscount;
  /** Masked without `expand: ["customer_pii"]`; absent in events. */
  customer?: PaymentPageOrderCustomer;
  /** Only with `expand: ["customer_pii"]`. */
  answers?: PaymentPageAnswer[];
  paid_at?: Timestamp | null;
  livemode: boolean;
  created_at: Timestamp;
}

/** Without `lines`, everything of the order that is not back in stock yet goes back. */
export interface PaymentPageOrderRestockParams {
  /** At most the line's `quantity` minus its `restocked`, per item. */
  lines?: { item_id: string; quantity: number }[];
}

export interface PaymentPageOrderListParams {
  limit?: number;
  starting_after?: string;
  payment_page_id?: string;
  /** The order this payment paid. */
  payment_id?: string;
  status?: PaymentPageOrderStatus;
  /** `gte` and `lt` are supported. */
  created?: RangeFilter<string>;
  /** `["customer_pii"]` unmasks the customers and adds `answers` (scope `customers:read_pii`; audited). */
  expand?: string[];
}

// ---------------------------------------------------------------------------------------------
// Batches
// ---------------------------------------------------------------------------------------------

export type BatchType = Loose<"payment_links" | "refunds">;

/** `completed` once every row was tried; some may have failed. */
export type BatchStatus = Loose<"pending" | "running" | "completed" | "cancelled">;

export type BatchRowStatus = Loose<"pending" | "created" | "failed" | "skipped">;

/** Many payment links or refunds made in the background. */
export interface Batch {
  id: string;
  object: "batch";
  type: BatchType;
  name?: string;
  status: BatchStatus;
  /** Why PayMesh stopped the batch, for example because its API key was revoked. */
  error?: string;
  total: number;
  pending: number;
  /** Rows whose payment link or refund exists. A refund may still fail at the provider. */
  created: number;
  failed: number;
  /** Rows not made because the batch was cancelled. */
  skipped: number;
  /** The batch waits for a limit (`wait_reason`) and goes on then. */
  wait_until?: Timestamp;
  wait_reason?: string;
  livemode: boolean;
  created_at: Timestamp;
  completed_at?: Timestamp | null;
}

/** A row of a `refunds` batch. It names the payment by `payment_id` or by `order_id`, not both. */
export interface BatchRefundRow {
  payment_id?: string;
  /** The order whose paid payment is refunded. */
  order_id?: string;
  /** Without it, all that can still be refunded. */
  amount?: number;
  /** The currency `amount` was worked out in; the row fails if the payment is in another one. */
  currency?: string;
  reason?: RefundReason;
  speed?: RefundSpeed;
  /** Unique among your refunds. With one in every row, sending the same rows again refunds nothing twice. */
  refund_reference?: string;
  metadata?: Metadata;
  /** Take the payment's transfers back in proportion, as on `refunds.create`. Needs `payments:write` too. */
  reverse_transfers?: boolean;
}

/** Up to 1,000 rows of one kind, in a request of at most 256 KiB. */
export type BatchCreateParams =
  | {
      type: "payment_links";
      /** To find the batch again, such as the name of the spreadsheet. */
      name?: string;
      rows: PaymentLinkCreateParams[];
    }
  | {
      type: "refunds";
      /** To find the batch again, such as the name of the spreadsheet. */
      name?: string;
      rows: BatchRefundRow[];
    };

export interface BatchListParams {
  limit?: number;
  starting_after?: string;
  type?: BatchType;
  status?: BatchStatus;
}

/** One row of a batch, with what it made or why it was not made. */
export interface BatchRow {
  id: string;
  object: "batch_row";
  /** The row's place in the request, from 1. */
  row_number: number;
  status: BatchRowStatus;
  /** The payment link or refund made. */
  object_id?: string;
  /** The payment link's URL. */
  url?: string;
  error?: { code: string; param?: string; message: string };
  amount?: number;
  currency?: string;
  /** The link's `reference` or the refund's `refund_reference`. */
  reference?: string;
  payment_id?: string;
  order_id?: string;
}

export interface BatchRowListParams {
  limit?: number;
  starting_after?: string;
  status?: BatchRowStatus;
}

// ---------------------------------------------------------------------------------------------
// UPI QR codes
// ---------------------------------------------------------------------------------------------

/** `creating` until the provider confirms the code, `failed` when it refused it. */
export type QRCodeStatus = Loose<"creating" | "active" | "closed" | "failed">;

export type QRCodeUsage = Loose<"single_use" | "multiple_use">;

/** Why a closed code closed. */
export type QRCodeCloseReason = Loose<"paid" | "closed" | "expired">;

/** A UPI QR code that customers scan to pay. Its payments are payments with `qr_code_id`. */
export interface QRCode {
  id: string;
  object: "qr_code";
  status: QRCodeStatus;
  usage: QRCodeUsage;
  /** The fixed amount in minor units; `null` when the customer types the amount. */
  amount: number | null;
  currency: string;
  /** Shown on the code or in the customer's app where the provider supports it. */
  name?: string;
  description?: string;
  /** Your reference, unique in the account and mode. Payments of the code start their `order_id` with it. */
  reference?: string;
  customer_id?: string;
  connection_id: string;
  /** The adapter of the connection, e.g. `razorpay`. */
  provider?: string;
  /** The provider's image of the code, when it hosts one. */
  image_url?: string;
  /** The text the code encodes (`upi://pay?...`), when the provider gives it. */
  upi_uri?: string;
  /** An SVG image of the code drawn by PayMesh from `upi_uri`. Not in lists: retrieve the code for it. */
  svg?: string;
  /** PayMesh closes the code then. */
  expires_at: Timestamp | null;
  close_reason?: QRCodeCloseReason;
  closed_at?: Timestamp;
  /** Why a failed code was not made. */
  failure_message?: string;
  /** Payments received with the code. */
  payments_count: number;
  /** Their sum in minor units, before refunds. */
  amount_received: number;
  metadata: Metadata;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

export interface QRCodeCreateParams {
  /** Default `multiple_use`. */
  usage?: QRCodeUsage;
  /** A fixed amount in minor units. Needed for `single_use`; without it a `multiple_use` code lets the customer type the amount. */
  amount?: number;
  currency: string;
  /** Up to 40 characters. */
  name?: string;
  description?: string;
  /** Unique in the account and mode; up to 64 characters. */
  reference?: string;
  customer_id?: string;
  /** By default the first active connection, in routing order, whose provider makes codes. */
  connection_id?: string;
  /** When the code closes, at most five years ahead. A `single_use` code closes after 24 hours by default. */
  expires_at?: Timestamp;
  metadata?: Metadata;
}

export interface QRCodeListParams {
  limit?: number;
  starting_after?: string;
  status?: QRCodeStatus;
  usage?: QRCodeUsage;
  /** The code with this reference. */
  reference?: string;
}

export interface QRCodeTestPaymentParams {
  /** Minor units; needed only for a code without a fixed amount. */
  amount?: number;
}

// ---------------------------------------------------------------------------------------------
// Virtual accounts
// ---------------------------------------------------------------------------------------------

/** `creating` until the provider confirms the account, `failed` when it refused it. */
export type VirtualAccountStatus = Loose<"creating" | "active" | "closed" | "failed">;

/** `bank_account`: an account number with IFSC; `vpa`: a UPI ID. */
export type VirtualAccountReceiver = Loose<"bank_account" | "vpa">;

/** Why a closed account closed; `idle` when the provider closed it after long without credits. */
export type VirtualAccountCloseReason = Loose<"closed" | "expired" | "idle">;

/** How the payer's bank sent the money. */
export type BankTransferMode = Loose<"NEFT" | "RTGS" | "IMPS" | "UPI">;

/** Where customers send a bank transfer. Give it to your customer; it is not secret. */
export interface VirtualBankAccount {
  account_number: string;
  ifsc: string;
  bank_name?: string;
  beneficiary_name?: string;
}

/**
 * A bank account number (and IFSC), or a UPI ID, that customers pay into. Its credits are payments with
 * `virtual_account_id`.
 */
export interface VirtualAccount {
  id: string;
  object: "virtual_account";
  status: VirtualAccountStatus;
  receivers: VirtualAccountReceiver[];
  /** For a `bank_account` receiver. */
  bank_account?: VirtualBankAccount;
  /** The UPI ID customers can pay, for a `vpa` receiver. */
  vpa?: string;
  currency: string;
  name?: string;
  description?: string;
  /** Your reference, unique in the account and mode. Credits start their `order_id` with it. */
  reference?: string;
  customer_id?: string;
  connection_id: string;
  /** The adapter of the connection, e.g. `razorpay`. */
  provider?: string;
  /** The account closes then; `null` when it stays open until closed. */
  expires_at: Timestamp | null;
  close_reason?: VirtualAccountCloseReason;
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

export interface VirtualAccountCreateParams {
  /** `bank_account` (the default), `vpa`, or both. */
  receivers?: VirtualAccountReceiver[];
  currency?: string;
  /** Up to 40 characters. */
  name?: string;
  /** Up to 255 characters; copied to each credit. */
  description?: string;
  /** Unique in the account and mode; up to 64 characters. */
  reference?: string;
  customer_id?: string;
  /** By default the first active connection, in routing order, whose provider opens accounts. */
  connection_id?: string;
  /** When the account closes, at most five years ahead (Razorpay at least 15 minutes ahead). */
  expires_at?: Timestamp;
  metadata?: Metadata;
}

export interface VirtualAccountListParams {
  limit?: number;
  starting_after?: string;
  status?: VirtualAccountStatus;
  /** Accounts of this customer. */
  customer_id?: string;
  /** The account with this reference. */
  reference?: string;
}

export interface VirtualAccountTestTransferParams {
  /** Minor units. */
  amount: number;
  /** Default `NEFT`; `UPI` for an account with a UPI ID. */
  mode?: BankTransferMode;
}

// ---------------------------------------------------------------------------------------------
// Transfers (split payments)
// ---------------------------------------------------------------------------------------------

export type TransferRecipientStatus = Loose<"active" | "disabled">;

/** `creating` until the provider confirms the transfer. */
export type TransferStatus = Loose<"creating" | "pending" | "processed" | "failed" | "reversed" | "partially_reversed">;

/** `creating` until the provider confirms the reversal. */
export type TransferReversalStatus = Loose<"creating" | "succeeded" | "failed">;

/**
 * An account at the provider that payments can be transferred to (a Razorpay Route linked account, or any
 * id on the sandbox). PayMesh keeps only the provider's id and your label.
 */
export interface TransferRecipient {
  id: string;
  object: "transfer_recipient";
  connection_id: string;
  /** The provider's id of the account, e.g. Razorpay's `acc_...`. */
  provider_account_id: string;
  name: string;
  reference?: string;
  status: TransferRecipientStatus;
  metadata: Metadata;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

export interface TransferRecipientCreateParams {
  /** The provider's id of the account, e.g. Razorpay's `acc_...` (3 to 64 letters, digits, `_` or `-`). */
  provider_account_id: string;
  /** Up to 100 characters. */
  name: string;
  /** By default the first active connection, in routing order, whose provider makes transfers. */
  connection_id?: string;
  /** Up to 64 characters. */
  reference?: string;
  metadata?: Metadata;
}

export interface TransferRecipientUpdateParams {
  /** Up to 100 characters. */
  name?: string;
  /** `disabled` takes no new transfers; `active` enables it again. */
  status?: TransferRecipientStatus;
  metadata?: Metadata;
}

export interface TransferRecipientListParams {
  limit?: number;
  starting_after?: string;
  status?: TransferRecipientStatus;
  /** The recipient with this reference. */
  reference?: string;
}

/** Part of a payment sent on to a recipient account. */
export interface Transfer {
  id: string;
  object: "transfer";
  payment_id: string;
  recipient_id: string;
  /** Minor units. */
  amount: number;
  currency: string;
  status: TransferStatus;
  /** Minor units taken back by reversals. */
  amount_reversed: number;
  on_hold: boolean;
  /** The provider releases it then; `null` when held until released, or not held. */
  hold_until: Timestamp | null;
  /** The provider's settlement status of the recipient's money (e.g. `pending`, `on_hold`, `settled`). */
  settlement_status?: string;
  /** E.g. `provider_unconfirmed` when the provider never showed the transfer. */
  failure_code?: string;
  failure_message?: string;
  description?: string;
  metadata: Metadata;
  livemode: boolean;
  created_at: Timestamp;
  processed_at?: Timestamp;
}

/** One transfer in `transfers.create`. */
export interface TransferCreateItem {
  recipient_id: string;
  /** Minor units. */
  amount: number;
  /** The provider holds the money until it is released. */
  on_hold?: boolean;
  /** Needs `on_hold`; at most a year ahead. */
  hold_until?: Timestamp;
  /** Up to 255 characters. */
  description?: string;
  metadata?: Metadata;
}

export interface TransferCreateParams {
  /** 1 to 10 transfers. */
  transfers: TransferCreateItem[];
}

/** The transfers made by `transfers.create`, all on one page. */
export interface TransferList {
  object: "list";
  data: Transfer[];
  has_more: boolean;
  next_cursor: string | null;
}

export interface TransferListParams {
  limit?: number;
  starting_after?: string;
  payment_id?: string;
  recipient_id?: string;
  status?: TransferStatus;
}

/** Money taken back from a transfer's recipient. */
export interface TransferReversal {
  id: string;
  object: "transfer_reversal";
  transfer_id: string;
  /** Minor units. */
  amount: number;
  status: TransferReversalStatus;
  failure_message?: string;
  /** The refund that took this back (`reverse_transfers`). */
  refund_id?: string;
  livemode: boolean;
  created_at: Timestamp;
}

/** One movement of a recipient's money: a line of their statement. */
export interface TransferEntry {
  id: string;
  object: "transfer_entry";
  /** `transfer` reached the recipient; `reversal` was taken back. */
  type: Loose<"transfer" | "reversal">;
  recipient_id: string;
  transfer_id: string;
  payment_id: string;
  order_id?: string;
  /** Absent for a reversal made in the provider's dashboard. */
  reversal_id?: string;
  /** The refund that took it back (`reverse_transfers`). */
  refund_id?: string;
  /** Minor units; negative when taken back. */
  amount: number;
  currency: string;
  description?: string;
  livemode: boolean;
  /** When PayMesh recorded the movement. */
  created_at: Timestamp;
}

export interface TransferEntryListParams {
  limit?: number;
  starting_after?: string;
  /** Included. */
  from?: Timestamp;
  /** Not included. */
  to?: Timestamp;
  recipient_id?: string;
  transfer_id?: string;
  currency?: string;
}

/** What moved in a period, for one recipient and currency, or (by currency) for all recipients. Minor units. */
export interface TransferTotal {
  id: string;
  object: "transfer_total";
  recipient_id?: string;
  recipient_name?: string;
  recipient_reference?: string;
  currency: string;
  transferred: number;
  transfer_count: number;
  reversed: number;
  reversal_count: number;
  /** `transferred` less `reversed`; may be negative. */
  net: number;
  livemode: boolean;
}

export interface TransferTotalListParams {
  limit?: number;
  starting_after?: string;
  /** Included. At most 366 days before `to`. */
  from: Timestamp;
  /** Not included. */
  to: Timestamp;
  /** Default `recipient`. */
  group_by?: "recipient" | "currency";
  recipient_id?: string;
  currency?: string;
}

export interface TransferReversalCreateParams {
  /** Minor units; by default all that is left of the transfer. */
  amount?: number;
}

export interface TransferHoldParams {
  /** By default until released; at most a year ahead. */
  hold_until?: Timestamp;
}

/**
 * One transfer of a split plan, made once the payment is captured. Give either `amount` or `percent`.
 */
export interface TransferPlanItem {
  recipient_id: string;
  /** Minor units. */
  amount?: number;
  /**
   * Of the captured amount (0.01 to 100, at most two decimals), rounded down to the minor unit. The
   * only choice for payments whose amount varies (links paid in parts or at the customer's choice).
   */
  percent?: number;
  on_hold?: boolean;
  /** With `on_hold`, the transfer is released this many days after it is made (0 to 365); 0 holds it until released. */
  hold_days?: number;
  /** Up to 255 characters; copied to the transfer. */
  description?: string;
}

/**
 * `pending` until the payment is captured; `done` once its transfers were made; `failed` when they could
 * not be (`failure_message`); `skipped` when the payment was not captured.
 */
export type TransferPlanStatus = Loose<"pending" | "done" | "failed" | "skipped">;

/** The split plan of a payment and what became of it. */
export interface TransferPlan {
  object: "transfer_plan";
  payment_id: string;
  status: TransferPlanStatus;
  transfers: TransferPlanItem[];
  /** The transfers made, once `done`. */
  transfer_ids: string[];
  failure_message?: string;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

/**
 * `pending` until the refund succeeds (nothing is taken back before); `reversing` while its reversals
 * are being made; `done` once every one succeeded (or nothing was left to take back); `failed` when one
 * could not be made (`failure_message`; reverse the rest yourself); `skipped` when the refund did not succeed.
 */
export type RefundTransferReversalStatus = Loose<"pending" | "reversing" | "done" | "failed" | "skipped">;

/** How a refund created with `reverse_transfers` took the payment's transfers back. */
export interface RefundTransferReversal {
  object: "refund_transfer_reversal";
  refund_id: string;
  payment_id: string;
  status: RefundTransferReversalStatus;
  /** The reversals made, one per transfer with something to give back (`transfers.listReversals`). */
  reversal_ids: string[];
  failure_message?: string;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

// ---------------------------------------------------------------------------------------------
// Mandates
// ---------------------------------------------------------------------------------------------

export interface Mandate {
  id: string;
  object: "mandate";
  customer_id: string;
  connection_id: string;
  provider: string;
  method: PaymentMethod;
  status: MandateStatus;
  amount_rule: MandateAmountRule;
  max_amount: number;
  currency: string;
  frequency: MandateFrequency;
  start_at?: Timestamp;
  end_at?: Timestamp;
  provider_mandate_id?: string;
  next_action?: NextAction;
  /** Page where the customer approves the mandate. */
  checkout_url?: string;
  /** The provider has not confirmed the revocation yet. */
  /** Until then the customer can start the approval again. */
  approve_by?: Timestamp;
  revoke_requested_at?: Timestamp;
  failure_code?: string;
  failure_message?: string;
  created_at: Timestamp;
  livemode: boolean;
}

export interface MandateCreateParams {
  customer_id: string;
  method: PaymentMethod;
  amount_rule: MandateAmountRule;
  max_amount: number;
  currency: string;
  frequency: MandateFrequency;
  start_at?: Timestamp;
  end_at?: Timestamp;
  first_payment?: { amount: number };
  /** Until when the customer can approve: at most 30 days ahead, default 7 days. */
  approve_by?: Timestamp;
  return_url?: string;
  metadata?: Metadata;
}

export interface MandateListParams {
  limit?: number;
  starting_after?: string;
  customer_id?: string;
  status?: MandateStatus;
}

export interface MandateExecutionParams {
  amount: number;
  debit_at?: Timestamp;
  order_id: string;
  /** Splits this debit once it is captured. */
  transfers?: TransferPlanItem[];
}

// ---------------------------------------------------------------------------------------------
// Plans and subscriptions
// ---------------------------------------------------------------------------------------------

export type PlanFrequency = Loose<"daily" | "weekly" | "monthly" | "quarterly" | "half_yearly" | "yearly">;
export type SubscriptionStatus = Loose<"incomplete" | "active" | "past_due" | "unpaid" | "paused" | "cancelled" | "completed">;
export type SubscriptionChargeStatus = Loose<"processing" | "retrying" | "paid" | "unpaid" | "void">;
export type SubscriptionProration = "none" | "next_payment";
export type CouponDuration = Loose<"once" | "repeating" | "forever">;
/** Where a coupon can be used. */
export type CouponAppliesTo = Loose<"subscriptions" | "payment_pages">;

/** What a subscription costs and how often it is billed. */
export interface Plan {
  id: string;
  object: "plan";
  name: string;
  description: string;
  amount: number;
  currency: string;
  frequency: PlanFrequency;
  trial_days: number;
  active: boolean;
  metadata: Metadata;
  livemode: boolean;
  created_at: Timestamp;
}

/** A discount on the plan's price of subscriptions. Its terms never change. */
export interface Coupon {
  id: string;
  object: "coupon";
  /** What a customer types, in capitals. */
  code?: string;
  name: string;
  /** Basis points: 1000 is 10%. Either this or `amount_off`. */
  percent_off?: number;
  /** Minor units of `currency`; never more than the price. */
  amount_off?: number;
  currency?: string;
  /** `once`: the next payment; `repeating`: `duration_periods` payments; `forever`: all. */
  duration: CouponDuration;
  duration_periods?: number;
  max_redemptions?: number;
  redeem_by?: Timestamp;
  times_redeemed: number;
  active: boolean;
  /** Where it can be used; `payment_pages` needs a `code`, which customers type on pages with `allow_coupons`. */
  applies_to?: CouponAppliesTo[];
  metadata: Metadata;
  livemode: boolean;
  created_at: Timestamp;
}

/** A customer who is billed for a plan on a schedule. */
export interface Subscription {
  id: string;
  object: "subscription";
  customer_id: string;
  plan_id: string;
  plan_name: string;
  mandate_id: string;
  status: SubscriptionStatus;
  amount: number;
  currency: string;
  frequency: PlanFrequency;
  start_at?: Timestamp;
  trial_days: number;
  current_period_start?: Timestamp;
  current_period_end?: Timestamp;
  next_billing_at?: Timestamp;
  total_cycles?: number;
  cycles: number;
  cancel_at_period_end: boolean;
  cancelled_at?: Timestamp;
  cancellation_reason?: string;
  pause_reason?: string;
  notify_customer: boolean;
  /** The customer's page: payments, pay a failed one, cancel. */
  manage_url?: string;
  checkout_url?: string;
  /** Added to the next payment by prorated plan changes; negative: a credit, which carries over. */
  pending_amount: number;
  /** Why: they add up to `pending_amount`. */
  pending_lines: SubscriptionLine[];
  /** The credit an ended subscription had left that is not refunded yet; 0 while it lives. */
  refundable_credit: number;
  /** The coupon that reduces the next payments. */
  coupon_id?: string;
  /** Payments the coupon still reduces; absent with `coupon_id`: all. */
  coupon_periods_left?: number;
  /** Splits every payment; absent when there is no plan. */
  transfers?: TransferPlanItem[];
  /** The mandate the subscription moves to once the customer approves it; absent: no move is waiting. */
  pending_mandate?: SubscriptionPendingMandate;
  metadata: Metadata;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

/** A mandate move waiting for the customer's approval. Until then the subscription debits `mandate_id`. */
export interface SubscriptionPendingMandate {
  id: string;
  /** The move is dropped if the customer has not approved the mandate by then. */
  approve_by: Timestamp;
  /** Page where the customer approves the mandate. Returned for one subscription. */
  checkout_url?: string;
}

/** One part of a subscription payment. A credit is negative. */
export interface SubscriptionLine {
  description: string;
  amount: number;
  period_start?: Timestamp;
  /** Exclusive. */
  period_end?: Timestamp;
}

/** What a change of plan with proration would add to the next payment. */
export interface PlanChangePreview {
  object: "plan_change_preview";
  plan_id: string;
  /** The credit for the unused time and the charge for the rest of the period; empty when no period is running. */
  proration: SubscriptionLine[];
  proration_amount: number;
  next_payment_amount: number;
  currency: string;
  next_billing_at?: Timestamp;
  /** The frequency after the change; another one starts a new schedule at `next_billing_at`, without proration. */
  frequency: Plan["frequency"];
}

/** One billed period of a subscription. */
export interface SubscriptionCharge {
  id: string;
  object: "subscription_charge";
  subscription_id: string;
  plan_id: string;
  cycle: number;
  period_start: Timestamp;
  period_end: Timestamp;
  /** 0: a credit paid it (`paid`, no `payment_id`). */
  amount: number;
  currency: string;
  /** Add up to `amount`: the plan, and what plan changes owe or credit. Empty for older charges. */
  lines: SubscriptionLine[];
  status: SubscriptionChargeStatus;
  attempts: number;
  next_attempt_at?: Timestamp;
  payment_id?: string;
  duplicate_payment_id?: string;
  /** A page where the customer can pay this failed charge now. */
  pay_url?: string;
  failure_code?: string;
  failure_message?: string;
  paid_at?: Timestamp;
  livemode: boolean;
  created_at: Timestamp;
}

export interface PlanCreateParams {
  name: string;
  description?: string;
  amount: number;
  currency: string;
  frequency: PlanFrequency;
  trial_days?: number;
  metadata?: Metadata;
}

/** The price of a plan never changes. */
export interface PlanUpdateParams {
  name?: string;
  description?: string;
  active?: boolean;
  metadata?: Metadata;
}

export interface PlanListParams {
  limit?: number;
  starting_after?: string;
  active?: boolean;
}

/** Give `percent_off` (basis points), or `amount_off` with `currency`. */
export interface CouponCreateParams {
  code?: string;
  name: string;
  percent_off?: number;
  amount_off?: number;
  currency?: string;
  duration: "once" | "repeating" | "forever";
  /** Only with `duration: "repeating"`. */
  duration_periods?: number;
  max_redemptions?: number;
  redeem_by?: Timestamp;
  /** Default `["subscriptions"]`. `payment_pages` needs a `code`. */
  applies_to?: Array<"subscriptions" | "payment_pages">;
  metadata?: Metadata;
}

/** The terms of a coupon never change; `active: false` stops new redemptions. */
export interface CouponUpdateParams {
  name?: string;
  active?: boolean;
  /** Replaces the list. `payment_pages` needs the coupon to have a `code`. */
  applies_to?: Array<"subscriptions" | "payment_pages">;
  metadata?: Metadata;
}

export interface CouponListParams {
  limit?: number;
  starting_after?: string;
  active?: boolean;
  code?: string;
}

/** Give `method` to ask the customer for a new mandate, or `mandate_id`. */
export interface SubscriptionCreateParams {
  customer_id: string;
  plan_id: string;
  method?: PaymentMethod;
  mandate_id?: string;
  max_amount?: number;
  connection_id?: string;
  return_url?: string;
  start_at?: Timestamp;
  total_cycles?: number;
  notify_customer?: boolean;
  metadata?: Metadata;
  /** Id or code of a coupon. */
  coupon?: string;
  /** Splits every payment once it is captured. Percentages only. */
  transfers?: TransferPlanItem[];
}

/** A new plan applies from the next billing date. */
export interface SubscriptionUpdateParams {
  /** Takes back a planned cancellation. */
  cancel_at_period_end?: false;
  plan_id?: string;
  /** Only with `plan_id`. `next_payment` adds the price difference for the rest of the period to the next payment. */
  proration?: SubscriptionProration;
  total_cycles?: number;
  metadata?: Metadata;
  /** Id or code of a coupon, which replaces the current one from the next payment; `null` takes it away. */
  coupon?: string | null;
  /** Replaces the split plan for payments that start from now on; `null` ends it. */
  transfers?: TransferPlanItem[] | null;
}

export interface SubscriptionListParams {
  limit?: number;
  starting_after?: string;
  customer_id?: string;
  plan_id?: string;
  mandate_id?: string;
  status?: SubscriptionStatus;
}

export interface SubscriptionCancelParams {
  at_period_end?: boolean;
  reason?: string;
}

/** Body of `POST /v1/subscriptions/{id}/refund_credit`. Without `amount`, all the credit left. */
export interface SubscriptionCreditRefundParams {
  amount?: number;
  reason?: 'requested_by_customer' | 'duplicate' | 'fraudulent' | 'order_cancelled' | 'other';
}

/** The answer of `POST /v1/subscriptions/{id}/refund_credit`. */
export interface SubscriptionCreditRefund {
  object: 'subscription_credit_refund';
  subscription_id: string;
  /** What `refunds` pay back, in minor units. */
  amount: number;
  currency: string;
  refunds: Refund[];
  /** The credit still left to refund. */
  refundable_credit: number;
}

/** Body of `POST /v1/subscriptions/{id}/mandate_change`. Give either `mandate_id` or `method`. */
export interface SubscriptionMandateChangeParams {
  /** An existing mandate of the customer (`mdt_...`). */
  mandate_id?: string;
  /** Asks the customer to approve a new mandate. */
  method?: PaymentMethod;
  /** Only with `method`: the limit for each debit, in minor units. Default: the amount of the subscription. */
  max_amount?: number;
  /** Only with `method`: force the connection of the new mandate. */
  connection_id?: string;
  /** Only with `method`. */
  return_url?: string;
}

// ---------------------------------------------------------------------------------------------
// Invoices
// ---------------------------------------------------------------------------------------------

export type InvoiceKind = Loose<"invoice" | "credit_note">;
export type InvoiceStatus = Loose<"draft" | "issued">;
export type InvoiceDraftReason = Loose<"buyer_state_unknown" | "buyer_details_required" | "buyer_tax_id_invalid">;

/** One item. `amount` includes its tax; `tax_rate` is in basis points (1800 is 18%). */
export interface InvoiceLine {
  description: string;
  code?: string;
  quantity: number;
  unit?: string;
  amount: number;
  tax_rate: number;
  taxable_amount: number;
  tax_amount: number;
}

/** One tax on a document, e.g. CGST at "9" percent. */
export interface TaxPart {
  name: string;
  rate: string;
  amount: number;
}

/** The seller or the buyer. */
export interface InvoiceParty {
  name?: string;
  tax_id?: string;
  address?: Address;
}

/**
 * A tax invoice of a payment, or a credit note against one (`kind`). Prices include tax. An issued
 * document never changes; refunds get credit notes automatically. A draft waits for what
 * `draft_reason` names; the customer can complete it at `url`.
 */
export interface Invoice {
  id: string;
  object: "invoice";
  kind: InvoiceKind;
  status: InvoiceStatus;
  draft_reason?: InvoiceDraftReason;
  /** Consecutive per financial year, e.g. `INV-2627-00001`. */
  number?: string;
  title?: string;
  issued_at?: Timestamp;
  issue_date?: string;
  payment_id: string;
  order_id?: string;
  customer_id?: string;
  /** Credit notes: the invoice credited. */
  invoice_id?: string;
  /** Credit notes: the refund it was made for. */
  refund_id?: string;
  currency: string;
  amount: number;
  taxable_amount: number;
  tax_amount: number;
  amount_credited: number;
  lines: InvoiceLine[];
  taxes: TaxPart[];
  seller: InvoiceParty;
  /** Masked unless `expand: ["customer_pii"]`. */
  buyer?: InvoiceParty;
  place_of_supply?: { code: string; name: string };
  reason?: string;
  note?: string;
  /** The page of the document. */
  url?: string;
  livemode: boolean;
  created_at: Timestamp;
}

/** Everything is optional: what is not sent comes from the customer and the payment. */
export interface InvoiceCreateParams {
  buyer?: InvoiceParty;
  /** Must add up to the amount captured. */
  lines?: { description: string; code?: string; quantity?: number; unit?: string; amount: number; tax_rate?: number }[];
  /** India: a state (name, ISO or GST code), or `96` for other countries. */
  place_of_supply?: string;
  note?: string;
}

export interface InvoiceListParams {
  limit?: number;
  starting_after?: string;
  payment_id?: string;
  customer_id?: string;
  /** The credit notes of this invoice. */
  invoice_id?: string;
  /** The document with this number, such as INV-2627-00012. */
  number?: string;
  kind?: InvoiceKind;
  status?: InvoiceStatus;
  created?: RangeFilter<string>;
  expand?: string[];
}

export interface CreditNoteCreateParams {
  /** Tax included; at most what is left of the invoice. */
  amount: number;
  reason: string;
}

// ---------------------------------------------------------------------------------------------
// Disputes
// ---------------------------------------------------------------------------------------------

export interface Dispute {
  id: string;
  object: "dispute";
  payment_id: string;
  attempt_id: string;
  connection_id: string;
  provider: string;
  provider_dispute_id: string;
  amount: number;
  currency: string;
  reason: string;
  network_reason_code?: string;
  status: DisputeStatus;
  evidence_due_by?: Timestamp;
  evidence_submitted_at?: Timestamp;
  evidence?: DisputeEvidence;
  /** Only on a retrieved dispute that needs a response. */
  answer?: DisputeAnswer;
  closed_at?: Timestamp;
  created_at: Timestamp;
  updated_at: Timestamp;
  livemode?: boolean;
}

/** Saved or submitted evidence. */
export interface DisputeEvidence {
  file_ids: string[];
  file_types?: Record<string, string>;
  evidence: Record<string, string>;
  /** The provider's defence reason chosen for this answer. */
  defense_reason?: string;
  /** The provider's document type of each file, by file ID. */
  document_types?: Record<string, string>;
  /** Answered in the provider's dashboard. */
  handled_externally?: boolean;
  /** The provider has not confirmed the submission or acceptance yet. */
  submission_pending_since?: Timestamp;
  accept_pending_since?: Timestamp;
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
  /**
   * The evidence needs a `defense_reason` from `disputes.listDefenseReasons` and a document
   * type for each file (`document_types`).
   */
  defense_reasons?: boolean;
  /** The provider takes documents only; evidence text is refused. */
  no_text?: boolean;
  /** File content types the provider takes. Empty means every type PayMesh accepts. */
  content_types?: string[];
}

/**
 * How a defence reason needs a document type: `required` and `optional` take one file,
 * `one_or_more` several.
 */
export type DisputeDocumentRequirement = Loose<"required" | "one_or_more" | "optional" | "alternative">;

/**
 * One of a dispute's defence reasons (Adyen). A `required` or `one_or_more` document must be
 * sent unless it is `available` or the reason is `satisfied`.
 */
export interface DisputeDefenseReason {
  object: "defense_reason";
  /** The provider's code, sent as `defense_reason`. */
  code: string;
  /** The provider already has what this reason needs. */
  satisfied: boolean;
  documents: DisputeDefenseReasonDocument[];
}

export interface DisputeDefenseReasonDocument {
  /** The provider's document type, used in `document_types`. */
  code: string;
  requirement: DisputeDocumentRequirement;
  /** The provider already holds such a document for this dispute. */
  available?: boolean;
}

export interface DisputeListParams {
  limit?: number;
  starting_after?: string;
  payment_id?: string;
  status?: DisputeStatus;
}

export interface DisputeEvidenceParams {
  file_ids?: string[];
  /** What each file shows, by file ID (see `DisputeAnswer.file_types`). */
  file_types?: Record<string, string>;
  /**
   * Where `answer.defense_reasons` is true, the code of one of the dispute's defence reasons.
   * An empty string removes the saved one.
   */
  defense_reason?: string;
  /** The provider's document type of each file, by file ID, from the chosen reason. Replaces the saved ones. */
  document_types?: Record<string, string>;
  explanation?: string;
  /** Text fields by name; `null` removes a saved field. */
  evidence?: Record<string, unknown>;
  /** Sends the evidence to the provider, which is final. The default saves a draft. */
  submit?: boolean;
  /** Records an answer given in the provider's dashboard. Nothing is sent. */
  handled_externally?: boolean;
  [k: string]: unknown;
}

// ---------------------------------------------------------------------------------------------
// Events
// ---------------------------------------------------------------------------------------------

export interface EventData<T = Record<string, unknown>> {
  object: T;
  previous_attributes?: Record<string, unknown>;
  /** `payment.attempt_failed` carries the failed attempt here. */
  attempt?: PaymentAttempt;
  /** `customer.updated`: the fields that changed. The customer in `object` is masked; retrieve it to read them. */
  changed_fields?: string[];
  /** `customer.updated`: `api` (your key or dashboard user) or `customer_portal` (the customer). */
  via?: Loose<"api" | "customer_portal">;
  [k: string]: unknown;
}

/** Event envelope (07 §7.2.1). Dedupe on `id`; order per object with `sequence`. */
export interface Event<T = any> {
  id: string;
  object: "event";
  type: EventType;
  api_version: string;
  created_at: Timestamp;
  livemode: boolean;
  tenant_id: string;
  data: EventData<T>;
  sequence: number;
}

export interface EventListParams {
  limit?: number;
  starting_after?: string;
  type?: EventType;
  created?: RangeFilter<string>;
}

// ---------------------------------------------------------------------------------------------
// Administration
// ---------------------------------------------------------------------------------------------

export interface Adapter {
  code: string;
  display_name: string;
  version: string;
  maturity: AdapterMaturity;
  docs_url?: string;
  credentials: AdapterCredential[];
  settings_schema: Record<string, unknown>;
  methods: { type: PaymentMethodType; flows: string[]; verified: boolean }[];
  currencies: string[];
  live_allowed: boolean;
  /** What to do in the provider's dashboard, in order. */
  setup?: string[];
  /** The events to choose for the webhook in the provider's dashboard. */
  webhook_events?: string[];
  /** Set for an out-of-process adapter plugin. */
  plugin?: AdapterPlugin;
}

export interface AdapterCredential {
  name: string;
  label: string;
  secret: boolean;
  optional: boolean;
  /** Verifies inbound webhooks. */
  webhook?: boolean;
  /** Where to find the value at the provider. */
  help?: string;
  /** The value begins with one of these in this environment. */
  prefixes?: string[];
  /** The provider issues it once it has the webhook URL: create the connection without it, then rotate it in. */
  after_webhook?: boolean;
}

export interface AdapterPlugin {
  kind: 'launched' | 'socket' | 'address';
  state: 'up' | 'down' | 'starting';
  since: string;
  restarts: number;
}

export interface ConnectionFee {
  method: PaymentMethodType;
  network?: string;
  percent_bps?: number;
  fixed?: number;
  tax_bps?: number;
  currency?: string;
  [k: string]: unknown;
}

export interface Connection {
  id: string;
  object: "provider_connection";
  provider: string;
  display_name: string;
  environment: Environment;
  status: ConnectionStatus;
  enabled_methods: PaymentMethodType[];
  currencies: string[];
  limits: Record<string, unknown>;
  fees: ConnectionFee[];
  settings: Record<string, unknown>;
  allow_experimental: boolean;
  credential_fingerprint: string;
  webhook_url: string;
  adapter: { code: string; version: string; maturity: AdapterMaturity };
  /** When the last step of the connection check passed; absent until all have. */
  verified_at?: Timestamp;
  created_at: Timestamp;
  updated_at: Timestamp;
}

export interface ConnectionCreateParams {
  provider: string;
  display_name: string;
  environment: Environment;
  credentials: Record<string, string>;
  enabled_methods?: PaymentMethodType[];
  currencies?: string[];
  limits?: Record<string, unknown>;
  fees?: ConnectionFee[];
  settings?: Record<string, unknown>;
  allow_experimental?: boolean;
  /** `disabled_for_new_payments` keeps customers away until the connection is tested and enabled. A live connection must send it, unless `skip_check` is set. */
  status?: "active" | "disabled_for_new_payments";
  /** Make a live connection active before its connection check has passed; needs `skip_check_reason` (10 to 500 characters, audited). */
  skip_check?: boolean;
  skip_check_reason?: string;
}

export interface ConnectionVerification {
  object: "connection_verification";
  connection_id: string;
  verified: boolean;
  verified_at?: Timestamp;
  checks: {
    name: Loose<"credentials" | "payment" | "webhook" | "status_lookup" | "refund">;
    status: Loose<"passed" | "pending" | "failed">;
    passed_at?: Timestamp;
    message?: string;
    payment_id?: string;
    refund_id?: string;
  }[];
  livemode: boolean;
}

/** One check of the go-live report. */
export interface GoLiveItem {
  /** Stable identifier: public_url, production_mode, email, sandbox, outside_monitoring, live_connection, connections_checked, routing_policy, webhook_endpoint, alert_channel, two_step, live_api_key. New items may be added. */
  id: string;
  group: Loose<"instance" | "providers" | "operations" | "security">;
  title: string;
  status: Loose<"pass" | "warn" | "fail">;
  /** What was found and what to do. */
  message: string;
  /** Dashboard path where it is fixed; absent for instance settings. */
  fix?: string;
  objects?: { id: string; name: string; status: Loose<"pass" | "warn" | "fail">; detail?: string }[];
}

/** What the live environment and the server still need before real payments. */
export interface GoLiveReport {
  object: "go_live_report";
  /** No item failed, so real payments can work. Warnings may remain. */
  ready: boolean;
  status: Loose<"ready" | "ready_with_warnings" | "not_ready">;
  passed: number;
  warnings: number;
  failed: number;
  items: GoLiveItem[];
  checklist_url: string;
  checked_at: Timestamp;
}

export interface ConnectionTestPaymentParams {
  amount: number;
  currency: string;
}

export interface ConnectionUpdateParams {
  display_name?: string;
  enabled_methods?: PaymentMethodType[];
  currencies?: string[];
  limits?: Record<string, unknown>;
  fees?: ConnectionFee[];
  settings?: Record<string, unknown>;
  allow_experimental?: boolean;
}

export interface ConnectionRotateCredentialsParams {
  credentials: Record<string, string>;
  overlap_hours?: number;
}

export interface ConnectionHealth {
  connection_id: string;
  methods: {
    method: string;
    state: BreakerState;
    opened_at?: Timestamp;
    window: { requests: number; provider_failures: number; failure_ratio: number; p95_ms: number };
    updated_at: Timestamp;
  }[];
}

export interface ConnectionHealthOverrideParams {
  method: string;
  state: HealthOverrideState;
}

export interface ValidationResult {
  valid: boolean;
  issues?: { path: string; code: string; message: string }[];
  [k: string]: unknown;
}

export interface RoutingPolicyVersion {
  version: number;
  created_by: string;
  created_at: Timestamp;
  document_sha256: string;
}

export interface RoutingPolicy {
  id: string;
  object: "routing_policy";
  name: string;
  description?: string;
  active_version?: number;
  /** Policy document (06 §6.3). */
  draft: Record<string, unknown>;
  versions: RoutingPolicyVersion[];
  created_at: Timestamp;
}

export interface RoutingPolicyParams {
  name?: string;
  description?: string;
  /** Policy document (06 §6.3). */
  draft?: Record<string, unknown>;
  [k: string]: unknown;
}

export interface RoutingSimulateParams {
  payment: {
    amount: number;
    currency: string;
    payment_method: PaymentMethodType | PaymentMethod;
    customer?: CustomerInput;
    metadata?: Metadata;
    channel?: string;
  };
  policy_id?: string;
  document?: Record<string, unknown>;
}

/** Routing decision (06 §6.11). Shape is policy-engine defined; known members typed loosely. */
export interface RoutingDecision {
  id?: string;
  object?: string;
  payment_id?: string;
  candidates?: Record<string, unknown>[];
  exclusions?: Record<string, unknown>[];
  explanation?: unknown;
  [k: string]: unknown;
}

export interface WebhookEndpoint {
  id: string;
  object: "webhook_endpoint";
  url: string;
  events: string[];
  api_version: string;
  description?: string;
  status: WebhookEndpointStatus;
  /** Only in create / rotate_secret responses (`whsec_...`). */
  secret?: string;
  created_at: Timestamp;
}

export interface WebhookEndpointCreateParams {
  url: string;
  /** Supports wildcards, e.g. `payment.*`. */
  events: string[];
  api_version?: string;
  description?: string;
}

export interface WebhookEndpointUpdateParams {
  url?: string;
  events?: string[];
  api_version?: string;
  description?: string;
}

export interface Alert {
  id: string;
  object: "alert";
  /** For example `breaker_open` or `dispute_deadline`; new kinds can be added. */
  kind: string;
  severity: Loose<"warning" | "critical">;
  status: Loose<"open" | "ended">;
  summary: string;
  details: Record<string, unknown>;
  /** The affected object in the dashboard. */
  url: string;
  opened_at: Timestamp;
  ended_at: Timestamp | null;
  livemode: boolean;
}

export interface AlertChannel {
  id: string;
  object: "alert_channel";
  type: Loose<"email" | "slack" | "teams" | "webhook">;
  name: string;
  /** The e-mail address, or the host of the URL. */
  target: string;
  alerts: string[];
  status: Loose<"active" | "paused">;
  last_sent_at: Timestamp | null;
  last_error: string | null;
  last_error_at: Timestamp | null;
  livemode: boolean;
  created_at: Timestamp;
  /** Signs the messages of a `webhook` channel; only in the create response. */
  secret?: string;
  deleted?: boolean;
}

export interface AlertChannelCreateParams {
  type: "email" | "slack" | "teams" | "webhook";
  name: string;
  /** For `email`. */
  email?: string;
  /** For `slack`, `teams` and `webhook`. */
  url?: string;
  /** Default `["*"]`, every alert. */
  alerts?: string[];
}

export interface AlertChannelUpdateParams {
  name?: string;
  alerts?: string[];
  status?: "active" | "paused";
}

export interface AlertChannelTest {
  object: "alert_channel_test";
  sent: boolean;
  error: string | null;
}

/** A kind of customer message a message endpoint can ask for (`test` is only sent by `messageEndpoints.test`). */
export type CustomerMessageKind =
  | "payment_link"
  | "payment_link_reminder"
  | "subscription_approval"
  | "subscription_started"
  | "subscription_payment_failed"
  | "subscription_cancelled"
  | "subscription_continues"
  | "subscription_price_change"
  | "receipt";

/**
 * The merchant's https endpoint for SMS or WhatsApp messages to customers. PayMesh posts each message there
 * (`CustomerMessagePayload`, signed like a webhook) and the endpoint sends it with the merchant's own provider.
 */
export interface MessageEndpoint {
  id: string;
  object: "message_endpoint";
  channel: Loose<"sms" | "whatsapp">;
  /** The host of the URL; the URL itself is kept secret. */
  target: string;
  kinds: Loose<CustomerMessageKind>[];
  status: Loose<"active" | "paused">;
  last_sent_at?: Timestamp | null;
  last_error?: string | null;
  last_error_at?: Timestamp | null;
  livemode: boolean;
  created_at: Timestamp;
  /** Signs the messages (`PayMesh-Signature`, as webhooks); only in the create response. */
  secret?: string;
  deleted?: boolean;
}

export interface MessageEndpointCreateParams {
  /** https, public, as for webhook endpoints. */
  url: string;
  /** One endpoint per channel and environment. */
  channel: "sms" | "whatsapp";
  kinds: CustomerMessageKind[];
}

export interface MessageEndpointUpdateParams {
  kinds?: CustomerMessageKind[];
  status?: "active" | "paused";
}

export interface MessageEndpointTestParams {
  /** A phone number in international format, such as `+919800000000`. */
  to: string;
}

export interface MessageEndpointTest {
  object: "message_endpoint_test";
  message_id: string;
  /** False with the reason in `error` when the endpoint did not accept the message. */
  delivered: boolean;
  error?: string;
}

/** A message sent to a customer: the phone number is masked and the text is not kept. */
export interface CustomerMessage {
  id: string;
  object: "customer_message";
  endpoint_id: string;
  channel: Loose<"sms" | "whatsapp">;
  kind: Loose<CustomerMessageKind | "test">;
  /** `payment_link`, `subscription`, `payment` or `message_endpoint`. */
  object_type: string;
  object_id: string;
  /** The phone number, masked. */
  to: string;
  status: Loose<"queued" | "sent" | "failed">;
  attempts: number;
  last_error?: string | null;
  livemode: boolean;
  created_at: Timestamp;
  sent_at?: Timestamp | null;
}

export interface CustomerMessageListParams {
  status?: "queued" | "sent" | "failed";
  /** Messages about this payment link, subscription or payment. */
  object_id?: string;
}

/**
 * What a message endpoint receives. `text` is ready to send as SMS (at most 640 characters); for WhatsApp use
 * `template` (the kind) and `variables` with your approved template. Dedupe on `id`.
 * Verify and parse it with `webhooks.constructCustomerMessage`.
 */
export interface CustomerMessagePayload {
  id: string;
  object: "customer_message";
  kind: Loose<CustomerMessageKind | "test">;
  channel: Loose<"sms" | "whatsapp">;
  /** The customer's phone number in international format. */
  to: string;
  text: string;
  template: string;
  /** merchant, amount, url and, by kind, description, plan, date, price, order_id, expires_at. */
  variables: Record<string, string>;
  object_type: string;
  object_id: string;
  livemode: boolean;
  created_at: Timestamp;
}

/** What a scheduled export holds. */
export type ReportExportObject =
  | "payments"
  | "refunds"
  | "attempts"
  | "events"
  | "disputes"
  | "customers"
  | "reconciliation_items"
  | "invoices"
  | "transfers"
  | "transfer_entries";

/**
 * A report e-mailed to members of the account for the last day, week or month in the account's time zone:
 * a `summary` of the business, or an `export` of the records (a link to it in the dashboard).
 */
export interface ReportSchedule {
  id: string;
  object: "report_schedule";
  /** `summary` e-mails sales, refunds, disputes, customers, payment methods and failures; `export` makes an export and e-mails a link to it. */
  kind: Loose<"summary" | "export">;
  name: string;
  /** `daily` covers the day before; `weekly` Monday to Sunday before; `monthly` the calendar month before. */
  frequency: Loose<"daily" | "weekly" | "monthly">;
  /** Weekly only. 1 is Monday, 7 Sunday. */
  weekday?: number;
  /** Monthly only, 1 to 28. */
  month_day?: number;
  /** The hour it is sent (0 to 23), in the account's time zone. */
  hour: number;
  /** Summary only. */
  currency?: string;
  /** Export only. */
  objects?: Loose<ReportExportObject>[];
  /** Export only. */
  format?: Loose<"csv" | "jsonl">;
  /** Members of the account, by user id (`usr_...`). */
  recipients: string[];
  status: Loose<"active" | "paused">;
  /** When the next report is sent; `null` while paused. */
  next_run_at: Timestamp | null;
  livemode: boolean;
  created_at: Timestamp;
  updated_at: Timestamp;
}

export interface ReportScheduleCreateParams {
  kind: "summary" | "export";
  name: string;
  frequency: "daily" | "weekly" | "monthly";
  /** Required for `weekly`. 1 is Monday, 7 Sunday. */
  weekday?: number;
  /** Required for `monthly`, 1 to 28. */
  month_day?: number;
  /** 0 to 23 in the account's time zone. Default 9. */
  hour?: number;
  /** Summary only. Default, the account's currency. */
  currency?: string;
  /** Export only: what it holds. */
  objects?: ReportExportObject[];
  /** Export only. Default `csv`. */
  format?: "csv" | "jsonl";
  /** 1 to 20 members of the account, by user id. A summary needs members who may read analytics; an export, members who may make exports. */
  recipients: string[];
}

/** Absent fields are kept; the kind never changes. A new `frequency` needs its `weekday` or `month_day` in the same request. */
export interface ReportScheduleUpdateParams {
  name?: string;
  frequency?: "daily" | "weekly" | "monthly";
  weekday?: number;
  month_day?: number;
  hour?: number;
  /** Summary only. `""` goes back to the account's currency. */
  currency?: string;
  objects?: ReportExportObject[];
  format?: "csv" | "jsonl";
  recipients?: string[];
  /** `paused` stops the reports until it is `active` again. */
  status?: "active" | "paused";
}

/** An active member of the account who may receive a kind of report (`reportSchedules.listRecipients`). */
export interface ReportRecipient {
  /** The user id (`usr_...`) to put in `recipients`. */
  id: string;
  object: "report_recipient";
  name?: string;
  email: string;
  role: string;
}

export interface ReportRecipientListParams {
  kind: "summary" | "export";
}

/** One report sent by a schedule. */
export interface ReportRun {
  id: string;
  object: "report_run";
  schedule_id: string;
  period_from: Timestamp;
  period_to: Timestamp;
  /** Sent with `reportSchedules.send`, besides the schedule. */
  manual: boolean;
  status: Loose<"pending" | "sent" | "failed">;
  /** Export reports only. */
  export_id?: string;
  /** How many members it was e-mailed to. */
  recipients: number;
  /** Why it was not sent. */
  error?: string;
  created_at: Timestamp;
  sent_at: Timestamp | null;
}

export interface WebhookDelivery {
  id: string;
  object?: string;
  endpoint_id: string;
  event_id: string;
  event_type: EventType;
  status: WebhookDeliveryStatus;
  attempt_count: number;
  next_attempt_at?: Timestamp;
  last_status_code?: number;
  last_error?: string;
  last_response_excerpt?: string;
  delivered_at?: Timestamp;
  created_at: Timestamp;
}

export interface ApiKey {
  id: string;
  object: "api_key";
  name: string;
  kind: ApiKeyKind;
  environment: Environment;
  scopes: string[];
  ip_allowlist: string[];
  /** First 12 characters. */
  prefix: string;
  /** Only in create / roll responses. */
  secret?: string;
  expires_at?: Timestamp;
  last_used_at?: Timestamp;
  revoked_at?: Timestamp;
  created_at: Timestamp;
  /** Most the key may refund over any 24 hours, per currency, in minor units; null: no limit. */
  daily_refund_limit?: number | null;
}

export interface ApiKeyCreateParams {
  name: string;
  environment: Environment;
  kind?: ApiKeyKind;
  scopes?: string[];
  ip_allowlist?: string[];
  expires_at?: Timestamp;
  /** Minor units; caps the key's refunds over any 24 hours, per currency. Omit for no limit. */
  daily_refund_limit?: number;
}

/** Changes to a key; omitted fields stay as they are. Scopes and kind never change. */
export interface ApiKeyUpdateParams {
  name?: string;
  /** Minor units; null removes the limit. Also applies to the old key of a roll while it works. */
  daily_refund_limit?: number | null;
  /** Replaces the allowlist; [] lets the key be used from any address. */
  ip_allowlist?: string[];
}

/** Roll parameters. The spec allows an old-key expiry of 0–7 days but does not name the field. */
export interface ApiKeyRollParams {
  /** Hours (0–168) the old key keeps working. Field name assumed; extra keys are passed through. */
  old_key_expires_in_hours?: number;
  [k: string]: unknown;
}

export interface ReconciliationRun {
  id: string;
  object: "reconciliation_run";
  connection_id: string;
  source: ReconciliationSource;
  file_id?: string;
  period_start: Timestamp;
  period_end: Timestamp;
  status: JobStatus;
  summary?: {
    counts: Record<string, number>;
    amounts: Record<string, number>;
    fees_actual: number;
    fees_estimated: number;
    net_settled: number;
  };
  origin?: ReconciliationRunOrigin;
  created_at: Timestamp;
  completed_at?: Timestamp;
}

export interface ReconciliationRunCreateParams {
  connection_id: string;
  source: ReconciliationSource;
  period_start: Timestamp;
  period_end: Timestamp;
  file_id?: string;
}

export interface ReconciliationItem {
  id: string;
  object?: string;
  run_id: string;
  outcome: string;
  paymesh_object_type?: string;
  paymesh_object_id?: string;
  details: Record<string, unknown>;
  resolution?: string;
  resolved_by?: string;
  resolved_at?: Timestamp;
  note?: string;
}

export interface ReconciliationItemResolveParams {
  resolution: string;
  note?: string;
}

/** A provider payout. The parts are absent when the provider did not list its transactions. */
export interface Settlement {
  id: string;
  object: "settlement";
  connection_id: string;
  provider: string;
  provider_settlement_id: string;
  /** `in_transit`, `paid`, `failed` or `unknown`. `status` is the provider's own word. */
  state: string;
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
  /** `unconfirmed`, `received` or `missing`: set with `checkSettlementBank`. */
  bank_status: string;
  bank_note?: string;
  bank_checked_by?: string;
  bank_checked_at?: Timestamp;
  created_at: Timestamp;
  livemode: boolean;
}

export interface SettlementTransaction {
  id: string;
  object: "settlement_transaction";
  settlement_id: string;
  kind: string;
  amount: number;
  currency: string;
  fee?: number;
  tax?: number;
  net?: number;
  provider_payment_id?: string;
  provider_refund_id?: string;
  /** Set when PayMesh knows the payment. */
  payment_id?: string;
  refund_id?: string;
  occurred_at?: Timestamp;
}

export interface FeeAuditParams {
  connection_id?: string;
  from?: Timestamp;
  to?: Timestamp;
}

export interface AnalyticsSummaryParams {
  from?: Timestamp;
  to?: Timestamp;
  /** e.g. `"connection,method"`. */
  group_by?: string;
  [k: string]: unknown;
}

export interface AnalyticsSummary {
  from: Timestamp;
  to: Timestamp;
  rows: {
    connection_id?: string;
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
  }[];
}

export interface AnalyticsTimeseriesParams {
  metric: string;
  interval?: Loose<"minute" | "hour" | "day">;
  connection_id?: string;
  from?: Timestamp;
  to?: Timestamp;
  [k: string]: unknown;
}

export interface AnalyticsTimeseries {
  metric: string;
  interval: string;
  points: { t: Timestamp; value: number; n: number }[];
}

export interface AnalyticsOverview {
  today: { payments: number; amount_succeeded: number; success_rate: number };
  by_method: { method: string; success_rate: number; n: number }[];
  breakers_open: { connection_id: string; method: string; since: Timestamp }[];
  unknown_outcomes: number;
  webhook_health: { pending: number; failed_24h: number; dlq: number };
  reconciliation_discrepancies: number;
}

/** Query of `GET /v1/admin/analytics/subscriptions`. */
export interface SubscriptionMetricsParams {
  /** Default `month`; weeks start on Monday. */
  interval?: Loose<"day" | "week" | "month">;
  /** ISO 4217 code; default: the account's currency. */
  currency?: string;
  /** Default: the last 12 months, or 30 days for `day` and `week`; at most 400 periods. */
  from?: Timestamp;
  to?: Timestamp;
  [k: string]: unknown;
}

/** MRR at the moment of the request. Amounts in minor units. */
export interface SubscriptionMetricsCurrent {
  mrr: number;
  /** MRR × 12. */
  arr: number;
  /** Subscriptions that count in MRR. */
  subscriptions: number;
  customers: number;
  /** MRR per customer, rounded down. */
  arpu: number;
}

/**
 * One day, week or month. Amounts in minor units; `contraction` and `churn` are negative.
 * `net_new` is the sum of the five movements, so `mrr_end` is `mrr_start` plus `net_new`.
 */
export interface SubscriptionMetricsPeriod {
  start: Timestamp;
  end: Timestamp;
  mrr_start: number;
  mrr_end: number;
  new: number;
  expansion: number;
  reactivation: number;
  contraction: number;
  churn: number;
  net_new: number;
  subscriptions_start: number;
  subscriptions_end: number;
  /** Subscriptions that started counting, new or reactivated. */
  new_subscriptions: number;
  churned_subscriptions: number;
  /** churned_subscriptions ÷ subscriptions_start as a fraction (0.05 is 5 %); null when the period started with none. */
  subscription_churn_rate: number | null;
  /** −(churn + contraction) ÷ mrr_start as a positive fraction; null when the period started with no MRR. */
  revenue_churn_rate: number | null;
}

/**
 * Monthly recurring revenue now and its movements per period, in one currency, with periods in the
 * account's time zone. A subscription counts from its first billed period while it is `active` or
 * `past_due`, at the price of its next payment after its coupon's discount, normalised to a month.
 */
export interface SubscriptionMetrics {
  object: "subscription_metrics";
  currency: string;
  /** The account's time zone; periods start at its midnight. */
  timezone: string;
  interval: Loose<"day" | "week" | "month">;
  /** Start of the first period. */
  from: Timestamp;
  /** End of the last period. */
  to: Timestamp;
  current: SubscriptionMetricsCurrent;
  periods: SubscriptionMetricsPeriod[];
}

/** `churn`: cancelled, completed, unpaid or paused. `reactivation`: counts again after a churn. */
export type MrrMovementKind = Loose<"new" | "expansion" | "contraction" | "churn" | "reactivation">;

/** One change of a subscription's MRR. */
export interface MrrMovement {
  id: string;
  object: "mrr_movement";
  subscription_id: string;
  customer_id: string;
  plan_id: string;
  currency: string;
  kind: MrrMovementKind;
  /** Change in minor units, never 0. */
  mrr_delta: number;
  mrr_after: number;
  /** 1 when the subscription starts counting, -1 when it stops. */
  subscriber_delta: -1 | 0 | 1;
  /** The subscription's status after the change. */
  status: string;
  occurred_at: Timestamp;
  livemode: boolean;
}

/** Query of `GET /v1/admin/analytics/subscriptions/movements`. */
export interface MrrMovementListParams {
  limit?: number;
  starting_after?: string;
  currency?: string;
  kind?: MrrMovementKind;
  subscription_id?: string;
  from?: Timestamp;
  to?: Timestamp;
}

/** Query of `GET /v1/admin/analytics/revenue`. */
export interface AnalyticsRevenueParams {
  /** Default: the last 30 days; at most 366 days. */
  from?: Timestamp;
  to?: Timestamp;
  /** Default `day`; weeks start on Monday. At most 400 periods. */
  interval?: Loose<"day" | "week" | "month">;
  /** ISO 4217 code; default: the account's currency. Amounts in different currencies are never added up. */
  currency?: string;
  [k: string]: unknown;
}

/**
 * The totals of a period. Amounts in minor units. `success_rate` is succeeded ÷ payments that reached a
 * provider and ended; `refund_rate` is refunded_amount ÷ gross_volume; `dispute_rate` is disputes ÷ succeeded;
 * `net_volume` is gross_volume − refunded_amount − disputes_lost_amount.
 */
export interface AnalyticsRevenueKPIs {
  /** Payments created in the period. */
  payments: number;
  succeeded: number;
  failed: number;
  success_rate: number;
  /** Captured amount of the succeeded payments. */
  gross_volume: number;
  /** gross_volume ÷ succeeded, rounded down. */
  average_order_value: number;
  /** Refunds made in the period that succeeded. */
  refunds: number;
  refunded_amount: number;
  refund_rate: number;
  /** Disputes opened in the period. */
  disputes: number;
  disputed_amount: number;
  /** Amount of the period's disputes that were lost or accepted. */
  disputes_lost_amount: number;
  dispute_rate: number;
  net_volume: number;
  /** Fees and taxes providers reported on the period's successes. */
  fees_reported: number;
  /** From the connections' fee schedules, by whole days. */
  estimated_fees: number;
  /** Distinct customers with a succeeded payment. */
  customers: number;
}

/**
 * A period compared with the one before. Changes of amounts and counts are fractions (0.12 is 12 % more),
 * null when the period before had none; changes of rates are differences.
 */
export interface AnalyticsRevenueChange {
  gross_volume: number | null;
  net_volume: number | null;
  succeeded: number | null;
  average_order_value: number | null;
  customers: number | null;
  success_rate: number;
  refund_rate: number;
  dispute_rate: number;
}

/** One day, week or month of the revenue series. Amounts in minor units. */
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

/**
 * Revenue of a range in one currency, compared with the period of the same length before it, and per
 * day, week or month in the account's time zone. Computed from the payment records directly.
 */
export interface AnalyticsRevenue {
  object: "analytics_revenue";
  currency: string;
  /** The account's time zone; periods start at its midnight. */
  timezone: string;
  interval: Loose<"day" | "week" | "month">;
  from: Timestamp;
  to: Timestamp;
  current: AnalyticsRevenueKPIs;
  /** The period of the same length before `from`. */
  previous: AnalyticsRevenueKPIs;
  change: AnalyticsRevenueChange;
  periods: AnalyticsRevenuePeriod[];
  /** What the figures are (PayMesh records, not bank settlement). */
  label: string;
}

/**
 * What a breakdown splits payments by. The method details (card network and type, issuer country, UPI app,
 * bank, wallet) are those the provider reported; `failure_code` and `failure_category` split the failed
 * payments only; `hour_of_day` (0–23), `day_of_week` (1 Monday – 7 Sunday) and `weekday_hour`
 * (`<day>-<hour>`) are local time and return every key, in order.
 */
export type AnalyticsBreakdownDimension = Loose<
  | "method"
  | "provider"
  | "connection"
  | "source"
  | "channel"
  | "card_network"
  | "card_type"
  | "card_country"
  | "upi_app"
  | "bank"
  | "wallet"
  | "failure_code"
  | "failure_category"
  | "hour_of_day"
  | "day_of_week"
  | "weekday_hour"
>;

/** Query of `GET /v1/admin/analytics/breakdown`. */
export interface AnalyticsBreakdownParams {
  /** Default `method`. */
  dimension?: AnalyticsBreakdownDimension;
  /** Default: the last 30 days; at most 366 days. */
  from?: Timestamp;
  to?: Timestamp;
  /** ISO 4217 code; default: the account's currency. */
  currency?: string;
  /** Rows to return, 1–100; default 20. The rest are summed in `other`. */
  limit?: number;
  [k: string]: unknown;
}

/** One value of the dimension. Amounts in minor units. */
export interface AnalyticsBreakdownRow {
  /** The value of the dimension; empty when the payments have none. */
  key: string;
  /** A name for the key where there is one (a connection's display name, a weekday). */
  label?: string;
  /** The adapter of a connection row. */
  provider?: string;
  payments: number;
  succeeded: number;
  failed: number;
  success_rate: number;
  gross_volume: number;
  /** Amount of the failed payments. */
  failed_amount: number;
  average_order_value: number;
  /** Share of all payments (of the failed payments for failure dimensions). */
  payment_share: number;
  /** Share of the gross volume. */
  volume_share: number;
}

/** Payments of a range in one currency split by a dimension. */
export interface AnalyticsBreakdown {
  object: "analytics_breakdown";
  dimension: AnalyticsBreakdownDimension;
  currency: string;
  timezone: string;
  from: Timestamp;
  to: Timestamp;
  rows: AnalyticsBreakdownRow[];
  /** The rows past the limit summed, when there are any. */
  other?: AnalyticsBreakdownRow;
  label: string;
}

/** Query of `GET /v1/admin/analytics/customers`. */
export interface AnalyticsCustomersParams {
  /** Default: the last 30 days; at most 366 days. */
  from?: Timestamp;
  to?: Timestamp;
  /** ISO 4217 code; default: the account's currency. */
  currency?: string;
  /** Top customers to return, 1–100; default 10. */
  limit?: number;
  [k: string]: unknown;
}

/** A customer by what they paid in the range. Amounts in minor units. */
export interface AnalyticsTopCustomer {
  customer_id: string;
  reference?: string;
  payments: number;
  gross_volume: number;
  /** All their succeeded payments to date in the currency. */
  lifetime_value: number;
  first_paid_at: Timestamp;
  last_paid_at: Timestamp;
}

/**
 * Who paid in a range. Paying customers had a succeeded payment in the range: new ones had their first
 * then, returning ones had paid before; repeat customers paid more than once in the range. Guest payments
 * succeeded without a customer. Amounts in minor units.
 */
export interface AnalyticsCustomers {
  object: "analytics_customers";
  currency: string;
  timezone: string;
  from: Timestamp;
  to: Timestamp;
  paying_customers: number;
  new_customers: number;
  returning_customers: number;
  repeat_customers: number;
  /** repeat_customers ÷ paying_customers. */
  repeat_rate: number;
  /** Customer records created in the range. */
  customers_created: number;
  /** Per paying customer, rounded down. */
  revenue_per_customer: number;
  payments_per_customer: number;
  average_lifetime_value: number;
  guest_payments: number;
  guest_volume: number;
  customer_volume: number;
  top_customers: AnalyticsTopCustomer[];
  label: string;
}

/** Query of `GET /v1/admin/analytics/funnel`. */
export interface AnalyticsFunnelParams {
  /** Default: the last 30 days; at most 366 days. */
  from?: Timestamp;
  to?: Timestamp;
  [k: string]: unknown;
}

/** One step of a funnel. */
export interface AnalyticsFunnelStep {
  step: string;
  count: number;
  /** The count over the first step's. */
  rate: number;
}

/** Where payments are lost in a range. Counts of every currency. */
export interface AnalyticsFunnel {
  object: "analytics_funnel";
  from: Timestamp;
  to: Timestamp;
  /** Checkout sessions created → a payment was started → completed. */
  checkout: AnalyticsFunnelStep[];
  /** Sessions that expired or were cancelled without a payment. */
  checkout_closed: number;
  /** Payments created → reached a provider → succeeded. */
  payments: AnalyticsFunnelStep[];
  /** Drop-offs of the payments that reached a provider. */
  failed: number;
  /** Expired or cancelled. */
  abandoned: number;
  /** Not ended yet. */
  pending: number;
  /** Succeeded payments that needed more than one attempt (failover or reattempt). */
  recovered_by_retry: number;
  /** Payment links created in the range → paid in part or whole → completed. */
  payment_links: AnalyticsFunnelStep[];
  label: string;
}

/** Response of DELETE endpoints that return no object. */
export interface DeletedObject {
  id?: string;
  object?: string;
  deleted?: boolean;
  [k: string]: unknown;
}

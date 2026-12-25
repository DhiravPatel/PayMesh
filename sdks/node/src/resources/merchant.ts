import type { RequestOptions, WithResponse } from "../core.js";
import type { ListParams, PagePromise } from "../pagination.js";
import type {
  Batch,
  BatchCreateParams,
  BatchListParams,
  BatchRow,
  BatchRowListParams,
  CheckoutSession,
  CheckoutSessionCreateParams,
  Customer,
  CustomerCreateParams,
  CustomerListParams,
  CustomerPortalSession,
  CustomerPortalSessionCreateParams,
  CustomerPortalSessionListParams,
  CustomerUpdateParams,
  DeletedObject,
  Dispute,
  DisputeDefenseReason,
  DisputeEvidenceParams,
  DisputeListParams,
  CreditNoteCreateParams,
  Coupon,
  CouponCreateParams,
  CouponListParams,
  CouponUpdateParams,
  Event,
  EventListParams,
  ExpandParams,
  Export,
  Invoice,
  InvoiceCreateParams,
  InvoiceListParams,
  Mandate,
  MandateCreateParams,
  MandateExecutionParams,
  MandateListParams,
  Plan,
  PlanChangePreview,
  PlanCreateParams,
  PlanListParams,
  PlanUpdateParams,
  Subscription,
  SubscriptionCancelParams,
  SubscriptionCharge,
  SubscriptionCreateParams,
  SubscriptionListParams,
  SubscriptionMandateChangeParams,
  SubscriptionCreditRefund,
  SubscriptionCreditRefundParams,
  SubscriptionUpdateParams,
  Payment,
  PaymentLink,
  PaymentLinkCreateParams,
  PaymentLinkListParams,
  PaymentLinkUpdateParams,
  PaymentMethodToken,
  PaymentPage,
  PaymentPageCreateParams,
  PaymentPageListParams,
  PaymentPageOrder,
  PaymentPageOrderListParams,
  PaymentPageOrderRestockParams,
  PaymentPageUpdateParams,
  QRCode,
  QRCodeCreateParams,
  QRCodeListParams,
  QRCodeTestPaymentParams,
  VirtualAccount,
  VirtualAccountCreateParams,
  VirtualAccountListParams,
  VirtualAccountTestTransferParams,
  Transfer,
  TransferCreateParams,
  TransferEntry,
  TransferEntryListParams,
  TransferHoldParams,
  TransferList,
  TransferListParams,
  TransferPlan,
  TransferRecipient,
  TransferRecipientCreateParams,
  TransferRecipientListParams,
  TransferRecipientUpdateParams,
  TransferReversal,
  TransferReversalCreateParams,
  TransferTotal,
  TransferTotalListParams,
  Refund,
  RefundCreateParams,
  RefundListParams,
  RefundTransferReversal,
} from "../types.js";
import { APIResource, seg } from "./base.js";

/** `/v1/checkout/sessions` (04 §4.4). */
export class CheckoutSessions extends APIResource {
  /** Create a session; redirect to `url` (hosted) or pass `client_secret` to checkout.js (embedded). */
  create(params: CheckoutSessionCreateParams, options?: RequestOptions): Promise<WithResponse<CheckoutSession>> {
    return this._post<CheckoutSession>("/v1/checkout/sessions", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<CheckoutSession>> {
    return this._get<CheckoutSession>(`/v1/checkout/sessions/${seg(id)}`, undefined, options);
  }

  expire(id: string, options?: RequestOptions): Promise<WithResponse<CheckoutSession>> {
    return this._post<CheckoutSession>(`/v1/checkout/sessions/${seg(id)}/expire`, undefined, options);
  }
}

/** Namespace for `paymesh.checkout.sessions`. */
export class Checkout {
  readonly sessions: CheckoutSessions;
  constructor(client: ConstructorParameters<typeof CheckoutSessions>[0]) {
    this.sessions = new CheckoutSessions(client);
  }
}

/** `/v1/refunds` (04 §4.5). */
export class Refunds extends APIResource {
  /** Refund a succeeded payment (full remaining amount by default). */
  create(params: RefundCreateParams, options?: RequestOptions): Promise<WithResponse<Refund>> {
    return this._post<Refund>("/v1/refunds", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<Refund>> {
    return this._get<Refund>(`/v1/refunds/${seg(id)}`, undefined, options);
  }

  list(params?: RefundListParams, options?: RequestOptions): PagePromise<Refund> {
    return this._list<Refund>("/v1/refunds", params, options);
  }

  sync(id: string, options?: RequestOptions): Promise<WithResponse<Refund>> {
    return this._post<Refund>(`/v1/refunds/${seg(id)}/sync`, undefined, options);
  }

  /** Cancel a refund that has not been dispatched yet. */
  cancel(id: string, options?: RequestOptions): Promise<WithResponse<Refund>> {
    return this._post<Refund>(`/v1/refunds/${seg(id)}/cancel`, undefined, options);
  }

  /**
   * How a refund created with `reverse_transfers` took the payment's transfers back: `pending`,
   * `reversing`, `done` (`reversal_ids`), `failed` or `skipped`. 404 for a refund without `reverse_transfers`.
   */
  transferReversal(id: string, options?: RequestOptions): Promise<WithResponse<RefundTransferReversal>> {
    return this._get<RefundTransferReversal>(`/v1/refunds/${seg(id)}/transfer_reversal`, undefined, options);
  }
}

/** `/v1/customers` (04 §4.6). */
export class Customers extends APIResource {
  create(params: CustomerCreateParams, options?: RequestOptions): Promise<WithResponse<Customer>> {
    return this._post<Customer>("/v1/customers", params, options);
  }

  /** `{ expand: ["customer_pii"] }` unmasks PII (scope `customers:read_pii`). */
  retrieve(id: string, params?: ExpandParams, options?: RequestOptions): Promise<WithResponse<Customer>> {
    return this._get<Customer>(`/v1/customers/${seg(id)}`, params, options);
  }

  update(id: string, params: CustomerUpdateParams, options?: RequestOptions): Promise<WithResponse<Customer>> {
    return this._send<Customer>("PATCH", `/v1/customers/${seg(id)}`, params, options);
  }

  /** Deletion anonymises the customer; payments are retained. */
  delete(id: string, options?: RequestOptions): Promise<WithResponse<Customer>> {
    return this._send<Customer>("DELETE", `/v1/customers/${seg(id)}`, undefined, options);
  }

  list(params?: CustomerListParams, options?: RequestOptions): PagePromise<Customer> {
    return this._list<Customer>("/v1/customers", params, options);
  }

  /** Saved `pmt_` tokens of a customer. */
  listPaymentMethods(id: string, params?: ListParams, options?: RequestOptions): PagePromise<PaymentMethodToken> {
    return this._list<PaymentMethodToken>(`/v1/customers/${seg(id)}/payment_methods`, params, options);
  }

  deletePaymentMethod(id: string, paymentMethodId: string, options?: RequestOptions): Promise<WithResponse<DeletedObject>> {
    return this._send<DeletedObject>(
      "DELETE",
      `/v1/customers/${seg(id)}/payment_methods/${seg(paymentMethodId)}`,
      undefined,
      options,
    );
  }

  /**
   * Queue an export of everything PayMesh holds about the customer, in clear, for a data subject's
   * access request (`objects: ["customer_data"]`, `format: "json"`). Needs the `exports:write` and
   * `customers:read_pii` scopes. Download the file with `GET /v1/admin/exports/{id}/download` once
   * the export is `completed`.
   */
  exportData(id: string, options?: RequestOptions): Promise<WithResponse<Export>> {
    return this._post<Export>(`/v1/customers/${seg(id)}/data_export`, undefined, options);
  }
}

/** `/v1/customer_portal/sessions` (scope `customers:write`). */
export class CustomerPortalSessions extends APIResource {
  /** Open the portal for one customer; send them to `url`, which only this response carries. */
  create(params: CustomerPortalSessionCreateParams, options?: RequestOptions): Promise<WithResponse<CustomerPortalSession>> {
    return this._post<CustomerPortalSession>("/v1/customer_portal/sessions", params, options);
  }

  /** A customer's portal links, newest first, without their secrets. */
  list(params: CustomerPortalSessionListParams, options?: RequestOptions): PagePromise<CustomerPortalSession> {
    return this._list<CustomerPortalSession>("/v1/customer_portal/sessions", params, options);
  }

  /** The link stops working at once. */
  expire(id: string, options?: RequestOptions): Promise<WithResponse<CustomerPortalSession>> {
    return this._post<CustomerPortalSession>(`/v1/customer_portal/sessions/${seg(id)}/expire`, undefined, options);
  }
}

/** Namespace for `paymesh.customerPortal.sessions`. */
export class CustomerPortal {
  readonly sessions: CustomerPortalSessions;
  constructor(client: ConstructorParameters<typeof CustomerPortalSessions>[0]) {
    this.sessions = new CustomerPortalSessions(client);
  }
}

/** `/v1/payment_links` (04 §4.7). */
export class PaymentLinks extends APIResource {
  create(params: PaymentLinkCreateParams, options?: RequestOptions): Promise<WithResponse<PaymentLink>> {
    return this._post<PaymentLink>("/v1/payment_links", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<PaymentLink>> {
    return this._get<PaymentLink>(`/v1/payment_links/${seg(id)}`, undefined, options);
  }

  list(params?: PaymentLinkListParams, options?: RequestOptions): PagePromise<PaymentLink> {
    return this._list<PaymentLink>("/v1/payment_links", params, options);
  }

  /**
   * Change a link that is not `completed` (else `409`). Absent fields are kept; `null` clears
   * `expires_at`, `max_uses`, `customer_notify`, `reference`, `min_partial_amount`, `reminder_days`,
   * `min_amount`, `max_amount` and `presets`.
   */
  update(id: string, params: PaymentLinkUpdateParams, options?: RequestOptions): Promise<WithResponse<PaymentLink>> {
    return this._send<PaymentLink>("PATCH", `/v1/payment_links/${seg(id)}`, params, options);
  }

  deactivate(id: string, options?: RequestOptions): Promise<WithResponse<PaymentLink>> {
    return this._post<PaymentLink>(`/v1/payment_links/${seg(id)}/deactivate`, undefined, options);
  }

  /** Let a deactivated link take payments again; `409` when it has expired or completed meanwhile. */
  activate(id: string, options?: RequestOptions): Promise<WithResponse<PaymentLink>> {
    return this._post<PaymentLink>(`/v1/payment_links/${seg(id)}/activate`, undefined, options);
  }

  /** E-mail an active live link to its `customer_notify.email` again (at most once an hour). */
  send(id: string, options?: RequestOptions): Promise<WithResponse<PaymentLink>> {
    return this._post<PaymentLink>(`/v1/payment_links/${seg(id)}/send`, undefined, options);
  }
}

/** `/v1/payment_pages`. */
export class PaymentPages extends APIResource {
  /** Create a public page with things to pay for; share its `url`. */
  create(params: PaymentPageCreateParams, options?: RequestOptions): Promise<WithResponse<PaymentPage>> {
    return this._post<PaymentPage>("/v1/payment_pages", params, options);
  }

  /** `{ expand: ["qr_code"] }` adds a QR code of the page's address as an SVG image. */
  retrieve(id: string, params?: ExpandParams, options?: RequestOptions): Promise<WithResponse<PaymentPage>> {
    return this._get<PaymentPage>(`/v1/payment_pages/${seg(id)}`, params, options);
  }

  list(params?: PaymentPageListParams, options?: RequestOptions): PagePromise<PaymentPage> {
    return this._list<PaymentPage>("/v1/payment_pages", params, options);
  }

  /**
   * Absent fields are kept; an empty text clears an optional one and `null` clears `expires_at`.
   * `items` and `fields` replace the whole list. Customers who already continued to the payment
   * keep what they chose.
   */
  update(id: string, params: PaymentPageUpdateParams, options?: RequestOptions): Promise<WithResponse<PaymentPage>> {
    return this._send<PaymentPage>("PATCH", `/v1/payment_pages/${seg(id)}`, params, options);
  }

  /** Open a deactivated page again. */
  activate(id: string, options?: RequestOptions): Promise<WithResponse<PaymentPage>> {
    return this._post<PaymentPage>(`/v1/payment_pages/${seg(id)}/activate`, undefined, options);
  }

  /** Close the page. A payment already waiting for the customer may still complete. */
  deactivate(id: string, options?: RequestOptions): Promise<WithResponse<PaymentPage>> {
    return this._post<PaymentPage>(`/v1/payment_pages/${seg(id)}/deactivate`, undefined, options);
  }
}

/** `/v1/payment_page_orders`. */
export class PaymentPageOrders extends APIResource {
  /** `{ expand: ["customer_pii"] }` unmasks the customer and adds `answers` (scope `customers:read_pii`; audited). */
  retrieve(id: string, params?: ExpandParams, options?: RequestOptions): Promise<WithResponse<PaymentPageOrder>> {
    return this._get<PaymentPageOrder>(`/v1/payment_page_orders/${seg(id)}`, params, options);
  }

  /** Newest first. Unpaid orders are kept. */
  list(params?: PaymentPageOrderListParams, options?: RequestOptions): PagePromise<PaymentPageOrder> {
    return this._list<PaymentPageOrder>("/v1/payment_page_orders", params, options);
  }

  /**
   * Puts items of a paid order back into their stock, for example after a refund: each item's `sold` goes down and the
   * order's lines count what went back (`restocked`), so nothing goes back twice. The order and its payment do not change.
   */
  restock(id: string, params: PaymentPageOrderRestockParams = {}, options?: RequestOptions): Promise<WithResponse<PaymentPageOrder>> {
    return this._post<PaymentPageOrder>(`/v1/payment_page_orders/${seg(id)}/restock`, params, options);
  }
}

/** `/v1/batches`: many payment links or refunds at once. */
export class Batches extends APIResource {
  /**
   * Make up to 1,000 payment links or refunds in the background. Every row is checked first: if any
   * has a mistake, nothing is made and the error's `details.rows` lists them.
   */
  create(params: BatchCreateParams, options?: RequestOptions): Promise<WithResponse<Batch>> {
    return this._post<Batch>("/v1/batches", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<Batch>> {
    return this._get<Batch>(`/v1/batches/${seg(id)}`, undefined, options);
  }

  list(params?: BatchListParams, options?: RequestOptions): PagePromise<Batch> {
    return this._list<Batch>("/v1/batches", params, options);
  }

  /** The rows in the order of the request, with what each made or why it was not made. */
  listRows(id: string, params?: BatchRowListParams, options?: RequestOptions): PagePromise<BatchRow> {
    return this._list<BatchRow>(`/v1/batches/${seg(id)}/rows`, params, options);
  }

  /** Skip the rows not made yet. What was made stays. */
  cancel(id: string, options?: RequestOptions): Promise<WithResponse<Batch>> {
    return this._post<Batch>(`/v1/batches/${seg(id)}/cancel`, undefined, options);
  }
}

/** `/v1/qr_codes`: UPI QR codes customers scan to pay. */
export class QRCodes extends APIResource {
  /**
   * Make a UPI QR code at a connection that makes them (Razorpay, or the sandbox in test mode). Usually
   * `active` in the answer, with `svg` and/or `image_url`; `creating` for a minute or two when the
   * provider did not answer, `failed` when it refused the code.
   */
  create(params: QRCodeCreateParams, options?: RequestOptions): Promise<WithResponse<QRCode>> {
    return this._post<QRCode>("/v1/qr_codes", params, options);
  }

  /** With the image of the code: `svg` when PayMesh can draw it, `image_url` when the provider hosts it. */
  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<QRCode>> {
    return this._get<QRCode>(`/v1/qr_codes/${seg(id)}`, undefined, options);
  }

  /** Newest first. Codes in a list have no `svg`; retrieve a code for its image. */
  list(params?: QRCodeListParams, options?: RequestOptions): PagePromise<QRCode> {
    return this._list<QRCode>("/v1/qr_codes", params, options);
  }

  /**
   * The code takes no more payments; a printed copy stops working. Closing a closed or failed code
   * changes nothing; a code still `creating` cannot be closed yet (`409`).
   */
  close(id: string, options?: RequestOptions): Promise<WithResponse<QRCode>> {
    return this._post<QRCode>(`/v1/qr_codes/${seg(id)}/close`, undefined, options);
  }

  /**
   * Test mode only: pay a sandbox code as a customer scanning it would. `amount` is needed for a code
   * without a fixed amount. Returns the code; the payment arrives through the sandbox's webhook.
   */
  testPayment(id: string, params?: QRCodeTestPaymentParams, options?: RequestOptions): Promise<WithResponse<QRCode>> {
    return this._post<QRCode>(`/v1/qr_codes/${seg(id)}/test_payment`, params, options);
  }
}

/** `/v1/virtual_accounts`: bank account numbers (with IFSC) and UPI IDs customers pay into. */
export class VirtualAccounts extends APIResource {
  /**
   * Open an account at a connection that opens them (Razorpay Smart Collect, or the sandbox in test mode).
   * Usually `active` in the answer, with `bank_account` and/or `vpa`; `creating` for a minute or two when
   * the provider did not answer, `failed` when it refused the account.
   */
  create(params?: VirtualAccountCreateParams, options?: RequestOptions): Promise<WithResponse<VirtualAccount>> {
    return this._post<VirtualAccount>("/v1/virtual_accounts", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<VirtualAccount>> {
    return this._get<VirtualAccount>(`/v1/virtual_accounts/${seg(id)}`, undefined, options);
  }

  /** Newest first. */
  list(params?: VirtualAccountListParams, options?: RequestOptions): PagePromise<VirtualAccount> {
    return this._list<VirtualAccount>("/v1/virtual_accounts", params, options);
  }

  /**
   * The account takes no more money; the provider returns later transfers to the payer. Closing a closed
   * or failed account changes nothing; an account still `creating` cannot be closed yet (`409`).
   */
  close(id: string, options?: RequestOptions): Promise<WithResponse<VirtualAccount>> {
    return this._post<VirtualAccount>(`/v1/virtual_accounts/${seg(id)}/close`, undefined, options);
  }

  /**
   * Test mode only: send money to a sandbox account as a customer's bank would. Returns the account; the
   * credit arrives as a payment through the sandbox's webhook.
   */
  testTransfer(id: string, params: VirtualAccountTestTransferParams, options?: RequestOptions): Promise<WithResponse<VirtualAccount>> {
    return this._post<VirtualAccount>(`/v1/virtual_accounts/${seg(id)}/test_transfer`, params, options);
  }
}

/** `/v1/transfer_recipients`: accounts at the provider that payments can be transferred to. */
export class TransferRecipients extends APIResource {
  /**
   * Registers a provider account (a Razorpay Route linked account `acc_...` opened and verified at
   * Razorpay, or any id on the sandbox). Needs `connections:write`.
   */
  create(params: TransferRecipientCreateParams, options?: RequestOptions): Promise<WithResponse<TransferRecipient>> {
    return this._post<TransferRecipient>("/v1/transfer_recipients", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<TransferRecipient>> {
    return this._get<TransferRecipient>(`/v1/transfer_recipients/${seg(id)}`, undefined, options);
  }

  /** Renames it, changes its metadata, or disables it (no new transfers) and enables it again. */
  update(id: string, params: TransferRecipientUpdateParams, options?: RequestOptions): Promise<WithResponse<TransferRecipient>> {
    return this._send<TransferRecipient>("PATCH", `/v1/transfer_recipients/${seg(id)}`, params, options);
  }

  /** Newest first. */
  list(params?: TransferRecipientListParams, options?: RequestOptions): PagePromise<TransferRecipient> {
    return this._list<TransferRecipient>("/v1/transfer_recipients", params, options);
  }
}

/** `/v1/transfers`: parts of captured payments sent on to recipient accounts (split payments). */
export class Transfers extends APIResource {
  /**
   * Sends parts of a captured payment to recipients of the connection that captured it (up to 10 at
   * once). Returns the transfers made: each `pending` or `processed`, `failed` if the provider refused
   * it, or `creating` when the provider did not answer (PayMesh then looks for it and never sends it again).
   */
  create(paymentId: string, params: TransferCreateParams, options?: RequestOptions): Promise<WithResponse<TransferList>> {
    return this._post<TransferList>(`/v1/payments/${seg(paymentId)}/transfers`, params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<Transfer>> {
    return this._get<Transfer>(`/v1/transfers/${seg(id)}`, undefined, options);
  }

  /** Newest first. */
  list(params?: TransferListParams, options?: RequestOptions): PagePromise<Transfer> {
    return this._list<Transfer>("/v1/transfers", params, options);
  }

  /**
   * Takes money back from the recipient: all that is left by default, or `amount`. Only a `processed` or
   * `partially_reversed` transfer. The reversal is `succeeded`, `failed` or `creating`.
   */
  reverse(id: string, params?: TransferReversalCreateParams, options?: RequestOptions): Promise<WithResponse<TransferReversal>> {
    return this._post<TransferReversal>(`/v1/transfers/${seg(id)}/reversals`, params, options);
  }

  /** The reversals of a transfer, oldest first. */
  listReversals(id: string, options?: RequestOptions): PagePromise<TransferReversal> {
    return this._list<TransferReversal>(`/v1/transfers/${seg(id)}/reversals`, undefined, options);
  }

  /** The provider holds the money until it is released, or until `hold_until`. */
  hold(id: string, params?: TransferHoldParams, options?: RequestOptions): Promise<WithResponse<Transfer>> {
    return this._post<Transfer>(`/v1/transfers/${seg(id)}/hold`, params, options);
  }

  /** Releases a held transfer; the recipient's settlement schedule still applies. */
  release(id: string, options?: RequestOptions): Promise<WithResponse<Transfer>> {
    return this._post<Transfer>(`/v1/transfers/${seg(id)}/release`, undefined, options);
  }

  /**
   * The split plan a payment was created with (directly, or through its checkout session or payment
   * link) and what became of it: `pending`, `done` (`transfer_ids`), `failed` or `skipped`.
   */
  retrievePlan(paymentId: string, options?: RequestOptions): Promise<WithResponse<TransferPlan>> {
    return this._get<TransferPlan>(`/v1/payments/${seg(paymentId)}/transfer_plan`, undefined, options);
  }

  /**
   * What reached recipients and what was taken back, newest first: the lines of their statements. The
   * entries of a period that is over do not change.
   */
  listEntries(params?: TransferEntryListParams, options?: RequestOptions): PagePromise<TransferEntry> {
    return this._list<TransferEntry>("/v1/transfer_entries", params, options);
  }

  /** What each recipient received in a period (a row per currency), or with `group_by: "currency"` what all of them did. */
  listTotals(params: TransferTotalListParams, options?: RequestOptions): PagePromise<TransferTotal> {
    return this._list<TransferTotal>("/v1/transfer_totals", params, options);
  }
}

/** `/v1/mandates` (04 §4.8). */
export class Mandates extends APIResource {
  create(params: MandateCreateParams, options?: RequestOptions): Promise<WithResponse<Mandate>> {
    return this._post<Mandate>("/v1/mandates", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<Mandate>> {
    return this._get<Mandate>(`/v1/mandates/${seg(id)}`, undefined, options);
  }

  list(params?: MandateListParams, options?: RequestOptions): PagePromise<Mandate> {
    return this._list<Mandate>("/v1/mandates", params, options);
  }

  /** `POST /v1/mandates/{id}/executions`: debit an active mandate; returns the mandate payment. */
  createExecution(id: string, params: MandateExecutionParams, options?: RequestOptions): Promise<WithResponse<Payment>> {
    return this._post<Payment>(`/v1/mandates/${seg(id)}/executions`, params, options);
  }

  pause(id: string, options?: RequestOptions): Promise<WithResponse<Mandate>> {
    return this._post<Mandate>(`/v1/mandates/${seg(id)}/pause`, undefined, options);
  }

  resume(id: string, options?: RequestOptions): Promise<WithResponse<Mandate>> {
    return this._post<Mandate>(`/v1/mandates/${seg(id)}/resume`, undefined, options);
  }

  revoke(id: string, options?: RequestOptions): Promise<WithResponse<Mandate>> {
    return this._post<Mandate>(`/v1/mandates/${seg(id)}/revoke`, undefined, options);
  }
}

/** `/v1/plans`. */
export class Plans extends APIResource {
  create(params: PlanCreateParams, options?: RequestOptions): Promise<WithResponse<Plan>> {
    return this._post<Plan>("/v1/plans", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<Plan>> {
    return this._get<Plan>(`/v1/plans/${seg(id)}`, undefined, options);
  }

  update(id: string, params: PlanUpdateParams, options?: RequestOptions): Promise<WithResponse<Plan>> {
    return this._send<Plan>("PATCH", `/v1/plans/${seg(id)}`, params, options);
  }

  list(params?: PlanListParams, options?: RequestOptions): PagePromise<Plan> {
    return this._list<Plan>("/v1/plans", params, options);
  }
}

/** `/v1/coupons`: discounts on subscriptions. */
export class Coupons extends APIResource {
  create(params: CouponCreateParams, options?: RequestOptions): Promise<WithResponse<Coupon>> {
    return this._post<Coupon>("/v1/coupons", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<Coupon>> {
    return this._get<Coupon>(`/v1/coupons/${seg(id)}`, undefined, options);
  }

  /** Only the name, `active` and metadata; `active: false` stops new redemptions. */
  update(id: string, params: CouponUpdateParams, options?: RequestOptions): Promise<WithResponse<Coupon>> {
    return this._send<Coupon>("PATCH", `/v1/coupons/${seg(id)}`, params, options);
  }

  list(params?: CouponListParams, options?: RequestOptions): PagePromise<Coupon> {
    return this._list<Coupon>("/v1/coupons", params, options);
  }
}

/** `/v1/subscriptions`: customers billed for a plan on a schedule. */
export class Subscriptions extends APIResource {
  create(params: SubscriptionCreateParams, options?: RequestOptions): Promise<WithResponse<Subscription>> {
    return this._post<Subscription>("/v1/subscriptions", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<Subscription>> {
    return this._get<Subscription>(`/v1/subscriptions/${seg(id)}`, undefined, options);
  }

  update(id: string, params: SubscriptionUpdateParams, options?: RequestOptions): Promise<WithResponse<Subscription>> {
    return this._send<Subscription>("PATCH", `/v1/subscriptions/${seg(id)}`, params, options);
  }

  /** What a change to `plan_id` with `proration: "next_payment"` would add to the next payment. Changes nothing. */
  previewPlanChange(id: string, params: { plan_id: string }, options?: RequestOptions): Promise<WithResponse<PlanChangePreview>> {
    return this._get<PlanChangePreview>(`/v1/subscriptions/${seg(id)}/plan_change_preview`, params, options);
  }

  list(params?: SubscriptionListParams, options?: RequestOptions): PagePromise<Subscription> {
    return this._list<Subscription>("/v1/subscriptions", params, options);
  }

  pause(id: string, options?: RequestOptions): Promise<WithResponse<Subscription>> {
    return this._post<Subscription>(`/v1/subscriptions/${seg(id)}/pause`, undefined, options);
  }

  resume(id: string, options?: RequestOptions): Promise<WithResponse<Subscription>> {
    return this._post<Subscription>(`/v1/subscriptions/${seg(id)}/resume`, undefined, options);
  }

  /** Cancels now, or with `at_period_end` on the next billing date. */
  cancel(id: string, params?: SubscriptionCancelParams, options?: RequestOptions): Promise<WithResponse<Subscription>> {
    return this._post<Subscription>(`/v1/subscriptions/${seg(id)}/cancel`, params, options);
  }

  /** Bills the next period or retry now (test mode). */
  billNow(id: string, options?: RequestOptions): Promise<WithResponse<Subscription>> {
    return this._post<Subscription>(`/v1/subscriptions/${seg(id)}/bill_now`, undefined, options);
  }

  /**
   * Moves the subscription to another mandate of the customer, or asks the customer to approve a
   * new one (`method`). It debits its current mandate until the new one is active.
   */
  changeMandate(id: string, params: SubscriptionMandateChangeParams, options?: RequestOptions): Promise<WithResponse<Subscription>> {
    return this._post<Subscription>(`/v1/subscriptions/${seg(id)}/mandate_change`, params, options);
  }

  /**
   * Refunds the credit a cancelled or completed subscription had left from its paid charges, newest
   * first. The refunds count toward the key's refund limits.
   */
  refundCredit(id: string, params: SubscriptionCreditRefundParams = {}, options?: RequestOptions): Promise<WithResponse<SubscriptionCreditRefund>> {
    return this._post<SubscriptionCreditRefund>(`/v1/subscriptions/${seg(id)}/refund_credit`, params, options);
  }

  /** Drops a waiting mandate move; the subscription stays on its current mandate. */
  cancelMandateChange(id: string, options?: RequestOptions): Promise<WithResponse<Subscription>> {
    return this._post<Subscription>(`/v1/subscriptions/${seg(id)}/mandate_change/cancel`, undefined, options);
  }

  listCharges(id: string, params?: { limit?: number; starting_after?: string }, options?: RequestOptions): PagePromise<SubscriptionCharge> {
    return this._list<SubscriptionCharge>(`/v1/subscriptions/${seg(id)}/charges`, params, options);
  }

  /** Debits an unpaid charge again. */
  retryCharge(id: string, chargeId: string, options?: RequestOptions): Promise<WithResponse<SubscriptionCharge>> {
    return this._post<SubscriptionCharge>(`/v1/subscriptions/${seg(id)}/charges/${seg(chargeId)}/retry`, undefined, options);
  }

  /** Gives up an unpaid charge, or records that it was paid another way. */
  voidCharge(id: string, chargeId: string, options?: RequestOptions): Promise<WithResponse<SubscriptionCharge>> {
    return this._post<SubscriptionCharge>(`/v1/subscriptions/${seg(id)}/charges/${seg(chargeId)}/void`, undefined, options);
  }
}

/** `/v1/invoices`: tax invoices of payments and credit notes. Prices include tax. */
export class Invoices extends APIResource {
  /** Issue the invoice of a succeeded payment now (`POST /v1/payments/{id}/invoice`). */
  create(paymentId: string, params?: InvoiceCreateParams, options?: RequestOptions): Promise<WithResponse<Invoice>> {
    return this._post<Invoice>(`/v1/payments/${seg(paymentId)}/invoice`, params ?? {}, options);
  }

  /** `{ expand: ["customer_pii"] }` unmasks the buyer (scope `customers:read_pii`). */
  retrieve(id: string, params?: ExpandParams, options?: RequestOptions): Promise<WithResponse<Invoice>> {
    return this._get<Invoice>(`/v1/invoices/${seg(id)}`, params, options);
  }

  list(params?: InvoiceListParams, options?: RequestOptions): PagePromise<Invoice> {
    return this._list<Invoice>("/v1/invoices", params, options);
  }

  /** For money returned outside PayMesh; refunds get their credit notes automatically. */
  createCreditNote(id: string, params: CreditNoteCreateParams, options?: RequestOptions): Promise<WithResponse<Invoice>> {
    return this._post<Invoice>(`/v1/invoices/${seg(id)}/credit_notes`, params, options);
  }
}

/** `/v1/disputes` (04 §4.9). */
export class Disputes extends APIResource {
  list(params?: DisputeListParams, options?: RequestOptions): PagePromise<Dispute> {
    return this._list<Dispute>("/v1/disputes", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<Dispute>> {
    return this._get<Dispute>(`/v1/disputes/${seg(id)}`, undefined, options);
  }

  /** Saves evidence and, with `submit`, sends it to the provider (up to 90 seconds with many files). */
  submitEvidence(id: string, params: DisputeEvidenceParams, options?: RequestOptions): Promise<WithResponse<Dispute>> {
    return this._post<Dispute>(`/v1/disputes/${seg(id)}/evidence`, params, options);
  }

  /**
   * Lists the defence reasons the provider offers, where `answer.defense_reasons` is true (Adyen).
   * Other providers answer `capability_not_supported`.
   */
  listDefenseReasons(id: string, options?: RequestOptions): PagePromise<DisputeDefenseReason> {
    return this._list<DisputeDefenseReason>(`/v1/disputes/${seg(id)}/defense_reasons`, undefined, options);
  }

  /** Concedes the dispute at the provider. This cannot be undone. */
  accept(id: string, options?: RequestOptions): Promise<WithResponse<Dispute>> {
    return this._post<Dispute>(`/v1/disputes/${seg(id)}/accept`, undefined, options);
  }

  /** Records a dispute that was accepted in the provider's dashboard. Nothing is sent. */
  recordAccepted(id: string, options?: RequestOptions): Promise<WithResponse<Dispute>> {
    return this._post<Dispute>(`/v1/disputes/${seg(id)}/accept`, { handled_externally: true }, options);
  }
}

/** `/v1/events` (04 §4.10): recover missed webhooks. */
export class Events extends APIResource {
  list(params?: EventListParams, options?: RequestOptions): PagePromise<Event> {
    return this._list<Event>("/v1/events", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<Event>> {
    return this._get<Event>(`/v1/events/${seg(id)}`, undefined, options);
  }
}

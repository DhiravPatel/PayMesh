import type { RequestOptions, WithResponse } from "../core.js";
import type { ListParams, PagePromise } from "../pagination.js";
import type {
  CheckoutSession,
  CheckoutSessionCreateParams,
  Customer,
  CustomerCreateParams,
  CustomerListParams,
  CustomerUpdateParams,
  DeletedObject,
  Dispute,
  DisputeEvidenceParams,
  DisputeListParams,
  Event,
  EventListParams,
  ExpandParams,
  Mandate,
  MandateCreateParams,
  MandateExecutionParams,
  MandateListParams,
  Payment,
  PaymentLink,
  PaymentLinkCreateParams,
  PaymentMethodToken,
  Refund,
  RefundCreateParams,
  RefundListParams,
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
}

/** `/v1/payment_links` (04 §4.7). */
export class PaymentLinks extends APIResource {
  create(params: PaymentLinkCreateParams, options?: RequestOptions): Promise<WithResponse<PaymentLink>> {
    return this._post<PaymentLink>("/v1/payment_links", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<PaymentLink>> {
    return this._get<PaymentLink>(`/v1/payment_links/${seg(id)}`, undefined, options);
  }

  list(params?: ListParams, options?: RequestOptions): PagePromise<PaymentLink> {
    return this._list<PaymentLink>("/v1/payment_links", params, options);
  }

  deactivate(id: string, options?: RequestOptions): Promise<WithResponse<PaymentLink>> {
    return this._post<PaymentLink>(`/v1/payment_links/${seg(id)}/deactivate`, undefined, options);
  }

  /** E-mail an active live link to its `customer_notify.email` again (at most once an hour). */
  send(id: string, options?: RequestOptions): Promise<WithResponse<PaymentLink>> {
    return this._post<PaymentLink>(`/v1/payment_links/${seg(id)}/send`, undefined, options);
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

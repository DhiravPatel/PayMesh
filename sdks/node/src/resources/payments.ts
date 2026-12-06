import type { RequestOptions, WithResponse } from "../core.js";
import type { PagePromise } from "../pagination.js";
import type {
  ExpandParams,
  Payment,
  PaymentCancelParams,
  PaymentCaptureParams,
  PaymentConfirmParams,
  PaymentCreateParams,
  PaymentListParams,
  PaymentReviewParams,
  PaymentTimeline,
} from "../types.js";
import { APIResource, seg } from "./base.js";

/** `/v1/payments` (04 §4.3). */
export class Payments extends APIResource {
  /** Create a payment. A decline is a payment result (`status: "failed"`), not an exception. */
  create(params: PaymentCreateParams, options?: RequestOptions): Promise<WithResponse<Payment>> {
    return this._post<Payment>("/v1/payments", params, options);
  }

  /** Retrieve a payment; `{ expand: ["attempts", "refunds"] }` inlines related objects. */
  retrieve(id: string, params?: ExpandParams, options?: RequestOptions): Promise<WithResponse<Payment>> {
    return this._get<Payment>(`/v1/payments/${seg(id)}`, params, options);
  }

  /** List payments (newest first). Await for one page or `for await` to auto-page. */
  list(params?: PaymentListParams, options?: RequestOptions): PagePromise<Payment> {
    return this._list<Payment>("/v1/payments", params, options);
  }

  /** Confirm a payment created with `confirm: false` (or change method before any attempt reached a provider). */
  confirm(id: string, params?: PaymentConfirmParams, options?: RequestOptions): Promise<WithResponse<Payment>> {
    return this._post<Payment>(`/v1/payments/${seg(id)}/confirm`, params, options);
  }

  /** Capture an `authorized` payment (full amount by default). */
  capture(id: string, params?: PaymentCaptureParams, options?: RequestOptions): Promise<WithResponse<Payment>> {
    return this._post<Payment>(`/v1/payments/${seg(id)}/capture`, params, options);
  }

  /** Cancel (or void) a payment that has not succeeded. */
  cancel(id: string, params?: PaymentCancelParams, options?: RequestOptions): Promise<WithResponse<Payment>> {
    return this._post<Payment>(`/v1/payments/${seg(id)}/cancel`, params, options);
  }

  /** Force a status inquiry at the provider (rate limited to 1 per payment per 10 s). */
  sync(id: string, options?: RequestOptions): Promise<WithResponse<Payment>> {
    return this._post<Payment>(`/v1/payments/${seg(id)}/sync`, undefined, options);
  }

  /** Approve or reject a payment in `requires_review`. */
  review(id: string, params: PaymentReviewParams, options?: RequestOptions): Promise<WithResponse<Payment>> {
    return this._post<Payment>(`/v1/payments/${seg(id)}/review`, params, options);
  }

  /** Attempts, routing decisions, observations, events and deliveries for one payment. */
  timeline(id: string, options?: RequestOptions): Promise<WithResponse<PaymentTimeline>> {
    return this._get<PaymentTimeline>(`/v1/payments/${seg(id)}/timeline`, undefined, options);
  }
}

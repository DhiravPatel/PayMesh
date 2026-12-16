package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Payment;
import io.paymesh.model.PayMeshObject;
import io.paymesh.model.Refund;
import io.paymesh.net.ApiRequestor;
import io.paymesh.param.PaymentCreateParams;
import io.paymesh.param.RefundCreateParams;
import java.util.Map;

/** Payments (spec 04 §4.3). A decline is a payment result (status failed), not an exception. */
public final class PaymentService extends BaseService {
  public PaymentService(ApiRequestor requestor) {
    super(requestor);
  }

  public Payment create(PaymentCreateParams params) {
    return create(params, RequestOptions.NONE);
  }

  public Payment create(PaymentCreateParams params, RequestOptions opts) {
    return request("POST", "/v1/payments", params, opts, Payment.class);
  }

  public Payment retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  /** Use {@code RequestOptions.builder().expand("attempts", "refunds")} to expand. */
  public Payment retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/payments/%s", id), null, opts, Payment.class);
  }

  /** Filters: status, order_id, customer_id, payment_link_id, qr_code_id, virtual_account_id, created ({@code Map.of("gte", ...)}), limit, … */
  public PagedList<Payment> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<Payment> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/payments", params, opts, Payment.class);
  }

  /** Body may add/override payment_method, return_url, browser_info. */
  public Payment confirm(String id, Map<String, Object> params, RequestOptions opts) {
    return request("POST", path("/v1/payments/%s/confirm", id), params, opts, Payment.class);
  }

  public Payment confirm(String id) {
    return confirm(id, null, RequestOptions.NONE);
  }

  /** Captures the full authorised amount. */
  public Payment capture(String id) {
    return capture(id, null, RequestOptions.NONE);
  }

  /** Partial capture when {@code amount} is set (capability capture.partial). */
  public Payment capture(String id, Long amount, RequestOptions opts) {
    return request("POST", path("/v1/payments/%s/capture", id), map("amount", amount), opts, Payment.class);
  }

  /** {@code reason}: requested_by_customer, duplicate, fraudulent, abandoned (nullable). */
  public Payment cancel(String id, String reason) {
    return cancel(id, reason, RequestOptions.NONE);
  }

  public Payment cancel(String id, String reason, RequestOptions opts) {
    return request("POST", path("/v1/payments/%s/cancel", id), map("reason", reason), opts, Payment.class);
  }

  /** Forces a provider status inquiry (rate limited to 1 per payment per 10 s). */
  public Payment sync(String id) {
    return sync(id, RequestOptions.NONE);
  }

  public Payment sync(String id, RequestOptions opts) {
    return request("POST", path("/v1/payments/%s/sync", id), null, opts, Payment.class);
  }

  /** {@code decision}: approve or reject (payments in requires_review). */
  public Payment review(String id, String decision) {
    return review(id, decision, RequestOptions.NONE);
  }

  public Payment review(String id, String decision, RequestOptions opts) {
    return request("POST", path("/v1/payments/%s/review", id), map("decision", decision), opts, Payment.class);
  }

  /** {@code POST /v1/payments/{id}/refunds}. */
  public Refund createRefund(String id, RefundCreateParams params) {
    return createRefund(id, params, RequestOptions.NONE);
  }

  public Refund createRefund(String id, RefundCreateParams params, RequestOptions opts) {
    return request("POST", path("/v1/payments/%s/refunds", id), params, opts, Refund.class);
  }

  /** Attempts, routing decisions, observations, events and deliveries (spec 14 §14.2). */
  public PayMeshObject timeline(String id) {
    return timeline(id, RequestOptions.NONE);
  }

  public PayMeshObject timeline(String id, RequestOptions opts) {
    return requestObject("GET", path("/v1/payments/%s/timeline", id), null, opts);
  }
}

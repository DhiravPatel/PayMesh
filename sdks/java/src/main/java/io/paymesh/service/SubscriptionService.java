package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.PlanChangePreview;
import io.paymesh.model.Subscription;
import io.paymesh.model.SubscriptionCharge;
import io.paymesh.model.SubscriptionCreditRefund;
import io.paymesh.net.ApiRequestor;
import java.util.Collections;
import java.util.Map;

/** Customers billed for a plan on a schedule. */
public final class SubscriptionService extends BaseService {
  public SubscriptionService(ApiRequestor requestor) {
    super(requestor);
  }

  /**
   * {@code transfers}, a list of {@link io.paymesh.model.TransferPlanItem#ofPercent}, splits every payment once it is captured
   * (percentages only).
   */
  public Subscription create(Map<String, Object> params) {
    return create(params, RequestOptions.NONE);
  }

  public Subscription create(Map<String, Object> params, RequestOptions opts) {
    return request("POST", "/v1/subscriptions", params, opts, Subscription.class);
  }

  public Subscription retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public Subscription retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/subscriptions/%s", id), null, opts, Subscription.class);
  }

  /**
   * A new plan applies from the next billing date. With {@code "proration": "next_payment"} (only with {@code plan_id}), the
   * price difference for the rest of the period is added to the next payment. {@code coupon} (id or code) replaces the coupon
   * from the next payment; a {@code null} value takes it away. {@code transfers} replaces the split plan for payments that
   * start from now on; a {@code null} value ends it.
   */
  public Subscription update(String id, Map<String, Object> params) {
    return update(id, params, RequestOptions.NONE);
  }

  public Subscription update(String id, Map<String, Object> params, RequestOptions opts) {
    return request("PATCH", path("/v1/subscriptions/%s", id), keepNulls(params, "coupon", "transfers"), opts, Subscription.class);
  }

  /** What a change to the plan with proration {@code next_payment} would add to the next payment. Changes nothing. */
  public PlanChangePreview previewPlanChange(String id, String planId) {
    return previewPlanChange(id, planId, RequestOptions.NONE);
  }

  public PlanChangePreview previewPlanChange(String id, String planId, RequestOptions opts) {
    return request("GET", path("/v1/subscriptions/%s/plan_change_preview", id), Collections.singletonMap("plan_id", planId), opts, PlanChangePreview.class);
  }

  public PagedList<Subscription> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<Subscription> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/subscriptions", params, opts, Subscription.class);
  }

  public Subscription pause(String id) {
    return pause(id, RequestOptions.NONE);
  }

  public Subscription pause(String id, RequestOptions opts) {
    return request("POST", path("/v1/subscriptions/%s/pause", id), null, opts, Subscription.class);
  }

  public Subscription resume(String id) {
    return resume(id, RequestOptions.NONE);
  }

  public Subscription resume(String id, RequestOptions opts) {
    return request("POST", path("/v1/subscriptions/%s/resume", id), null, opts, Subscription.class);
  }

  public Subscription billNow(String id) {
    return billNow(id, RequestOptions.NONE);
  }

  public Subscription billNow(String id, RequestOptions opts) {
    return request("POST", path("/v1/subscriptions/%s/bill_now", id), null, opts, Subscription.class);
  }

  /**
   * Moves the subscription to another mandate. Give either {@code mandate_id} (an existing mandate of the customer) or
   * {@code method} (asks the customer to approve a new one; with optional {@code max_amount}, {@code connection_id} and
   * {@code return_url}). It debits its current mandate until the new one is active; a waiting move is in
   * {@link Subscription#getPendingMandate()}.
   */
  public Subscription changeMandate(String id, Map<String, Object> params) {
    return changeMandate(id, params, RequestOptions.NONE);
  }

  public Subscription changeMandate(String id, Map<String, Object> params, RequestOptions opts) {
    return request("POST", path("/v1/subscriptions/%s/mandate_change", id), params, opts, Subscription.class);
  }

  /**
   * Refunds the credit a cancelled or completed subscription had left from its paid charges, newest first. Params:
   * optional {@code amount} (default: all the credit left) and {@code reason}. The refunds count toward the key's refund
   * limits.
   */
  public SubscriptionCreditRefund refundCredit(String id, Map<String, Object> params) {
    return refundCredit(id, params, RequestOptions.NONE);
  }

  public SubscriptionCreditRefund refundCredit(String id, Map<String, Object> params, RequestOptions opts) {
    return request("POST", path("/v1/subscriptions/%s/refund_credit", id), params == null ? Map.of() : params, opts, SubscriptionCreditRefund.class);
  }

  /** Drops a waiting mandate move; the subscription stays on its current mandate. */
  public Subscription cancelMandateChange(String id) {
    return cancelMandateChange(id, RequestOptions.NONE);
  }

  public Subscription cancelMandateChange(String id, RequestOptions opts) {
    return request("POST", path("/v1/subscriptions/%s/mandate_change/cancel", id), null, opts, Subscription.class);
  }

  public Subscription cancel(String id, Map<String, Object> params) {
    return cancel(id, params, RequestOptions.NONE);
  }

  public Subscription cancel(String id, Map<String, Object> params, RequestOptions opts) {
    return request("POST", path("/v1/subscriptions/%s/cancel", id), params, opts, Subscription.class);
  }

  public PagedList<SubscriptionCharge> listCharges(String id, Map<String, Object> params) {
    return listCharges(id, params, RequestOptions.NONE);
  }

  public PagedList<SubscriptionCharge> listCharges(String id, Map<String, Object> params, RequestOptions opts) {
    return list(path("/v1/subscriptions/%s/charges", id), params, opts, SubscriptionCharge.class);
  }

  public SubscriptionCharge retryCharge(String id, String chargeId) {
    return retryCharge(id, chargeId, RequestOptions.NONE);
  }

  public SubscriptionCharge retryCharge(String id, String chargeId, RequestOptions opts) {
    return request("POST", path("/v1/subscriptions/%s/charges/%s/retry", id, chargeId), null, opts, SubscriptionCharge.class);
  }

  public SubscriptionCharge voidCharge(String id, String chargeId) {
    return voidCharge(id, chargeId, RequestOptions.NONE);
  }

  public SubscriptionCharge voidCharge(String id, String chargeId, RequestOptions opts) {
    return request("POST", path("/v1/subscriptions/%s/charges/%s/void", id, chargeId), null, opts, SubscriptionCharge.class);
  }
}

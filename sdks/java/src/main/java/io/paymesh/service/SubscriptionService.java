package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Subscription;
import io.paymesh.model.SubscriptionCharge;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/** Customers billed for a plan on a schedule. */
public final class SubscriptionService extends BaseService {
  public SubscriptionService(ApiRequestor requestor) {
    super(requestor);
  }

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

  public Subscription update(String id, Map<String, Object> params) {
    return update(id, params, RequestOptions.NONE);
  }

  public Subscription update(String id, Map<String, Object> params, RequestOptions opts) {
    return request("PATCH", path("/v1/subscriptions/%s", id), params, opts, Subscription.class);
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

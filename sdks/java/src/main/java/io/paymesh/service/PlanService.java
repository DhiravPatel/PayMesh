package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Plan;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/**
 * Plans of subscriptions. The price of a plan never changes. {@code frequency}: daily, weekly, monthly, quarterly,
 * half_yearly or yearly; a daily plan paid by UPI uses an {@code as_presented} mandate.
 */
public final class PlanService extends BaseService {
  public PlanService(ApiRequestor requestor) {
    super(requestor);
  }

  public Plan create(Map<String, Object> params) {
    return create(params, RequestOptions.NONE);
  }

  public Plan create(Map<String, Object> params, RequestOptions opts) {
    return request("POST", "/v1/plans", params, opts, Plan.class);
  }

  public Plan retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public Plan retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/plans/%s", id), null, opts, Plan.class);
  }

  public Plan update(String id, Map<String, Object> params) {
    return update(id, params, RequestOptions.NONE);
  }

  public Plan update(String id, Map<String, Object> params, RequestOptions opts) {
    return request("PATCH", path("/v1/plans/%s", id), params, opts, Plan.class);
  }

  public PagedList<Plan> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<Plan> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/plans", params, opts, Plan.class);
  }
}

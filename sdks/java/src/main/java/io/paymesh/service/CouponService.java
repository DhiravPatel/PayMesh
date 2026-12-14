package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Coupon;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/**
 * Coupons: discounts on subscriptions and, with a code, on payment pages. Give {@code percent_off} (basis points: 1000 is
 * 10%), or {@code amount_off} with {@code currency}. {@code applies_to} lists where it can be used, {@code subscriptions}
 * (the default) and/or {@code payment_pages}, which needs a {@code code}. The terms never change.
 */
public final class CouponService extends BaseService {
  public CouponService(ApiRequestor requestor) {
    super(requestor);
  }

  public Coupon create(Map<String, Object> params) {
    return create(params, RequestOptions.NONE);
  }

  public Coupon create(Map<String, Object> params, RequestOptions opts) {
    return request("POST", "/v1/coupons", params, opts, Coupon.class);
  }

  public Coupon retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public Coupon retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/coupons/%s", id), null, opts, Coupon.class);
  }

  /**
   * Only the name, {@code active}, {@code applies_to} (replaces the list) and metadata; {@code "active": false} stops new
   * redemptions.
   */
  public Coupon update(String id, Map<String, Object> params) {
    return update(id, params, RequestOptions.NONE);
  }

  public Coupon update(String id, Map<String, Object> params, RequestOptions opts) {
    return request("PATCH", path("/v1/coupons/%s", id), params, opts, Coupon.class);
  }

  public PagedList<Coupon> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<Coupon> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/coupons", params, opts, Coupon.class);
  }
}

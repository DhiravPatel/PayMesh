package io.paymesh.service;

import io.paymesh.RequestOptions;
import io.paymesh.model.CheckoutSession;
import io.paymesh.net.ApiRequestor;
import io.paymesh.param.CheckoutSessionCreateParams;

/** Checkout sessions (spec 04 §4.4). Pass {@code clientSecret} to checkout.js, never your secret key. */
public final class CheckoutSessionService extends BaseService {
  public CheckoutSessionService(ApiRequestor requestor) {
    super(requestor);
  }

  public CheckoutSession create(CheckoutSessionCreateParams params) {
    return create(params, RequestOptions.NONE);
  }

  public CheckoutSession create(CheckoutSessionCreateParams params, RequestOptions opts) {
    return request("POST", "/v1/checkout/sessions", params, opts, CheckoutSession.class);
  }

  public CheckoutSession retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public CheckoutSession retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/checkout/sessions/%s", id), null, opts, CheckoutSession.class);
  }

  public CheckoutSession expire(String id) {
    return expire(id, RequestOptions.NONE);
  }

  public CheckoutSession expire(String id, RequestOptions opts) {
    return request("POST", path("/v1/checkout/sessions/%s/expire", id), null, opts, CheckoutSession.class);
  }
}

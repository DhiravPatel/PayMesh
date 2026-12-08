package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.PaymentLink;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/** Payment links (spec 04 §4.7). */
public final class PaymentLinkService extends BaseService {
  public PaymentLinkService(ApiRequestor requestor) {
    super(requestor);
  }

  /** {@code {amount, currency, description, expires_at, max_uses, customer_notify}}. */
  public PaymentLink create(Map<String, Object> params) {
    return create(params, RequestOptions.NONE);
  }

  public PaymentLink create(Map<String, Object> params, RequestOptions opts) {
    return request("POST", "/v1/payment_links", params, opts, PaymentLink.class);
  }

  public PaymentLink retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public PaymentLink retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/payment_links/%s", id), null, opts, PaymentLink.class);
  }

  public PagedList<PaymentLink> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<PaymentLink> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/payment_links", params, opts, PaymentLink.class);
  }

  public PaymentLink deactivate(String id) {
    return deactivate(id, RequestOptions.NONE);
  }

  public PaymentLink deactivate(String id, RequestOptions opts) {
    return request("POST", path("/v1/payment_links/%s/deactivate", id), null, opts, PaymentLink.class);
  }

  /** E-mails an active live link to its {@code customer_notify.email} again (at most once an hour). */
  public PaymentLink send(String id) {
    return send(id, RequestOptions.NONE);
  }

  public PaymentLink send(String id, RequestOptions opts) {
    return request("POST", path("/v1/payment_links/%s/send", id), null, opts, PaymentLink.class);
  }
}

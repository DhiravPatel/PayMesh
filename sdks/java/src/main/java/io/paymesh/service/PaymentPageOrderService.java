package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.PaymentPageOrder;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/**
 * Payment page orders ({@code /v1/payment_page_orders}). {@code expand("customer_pii")} unmasks the customer and adds the
 * answers (scope customers:read_pii; the read is audited).
 */
public final class PaymentPageOrderService extends BaseService {
  public PaymentPageOrderService(ApiRequestor requestor) {
    super(requestor);
  }

  public PaymentPageOrder retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public PaymentPageOrder retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/payment_page_orders/%s", id), null, opts, PaymentPageOrder.class);
  }

  /**
   * Newest first. Filters: {@code payment_page_id}, {@code payment_id} (the order it paid), {@code status} (open, paid) and
   * {@code created} ({@code {gte=..., lt=...}}). Unpaid orders are removed some weeks after their checkout session expired.
   */
  public PagedList<PaymentPageOrder> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<PaymentPageOrder> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/payment_page_orders", params, opts, PaymentPageOrder.class);
  }
}

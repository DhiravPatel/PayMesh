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
   * {@code created} ({@code {gte=..., lt=...}}). Unpaid orders are kept.
   */
  public PagedList<PaymentPageOrder> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<PaymentPageOrder> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/payment_page_orders", params, opts, PaymentPageOrder.class);
  }

  /**
   * Puts items of a paid order back into their stock, for example after a refund: each item's {@code sold} goes down and
   * the order's lines count what went back ({@code restocked}), so nothing goes back twice. Params: {@code lines}, a list
   * of {@code {item_id, quantity}}; without it (or with {@code null} params), everything not back yet goes back.
   */
  public PaymentPageOrder restock(String id, Map<String, Object> params) {
    return restock(id, params, RequestOptions.NONE);
  }

  public PaymentPageOrder restock(String id, Map<String, Object> params, RequestOptions opts) {
    return request("POST", path("/v1/payment_page_orders/%s/restock", id), params == null ? Map.of() : params, opts, PaymentPageOrder.class);
  }
}

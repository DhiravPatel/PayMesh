package io.paymesh.service;

import com.fasterxml.jackson.databind.node.NullNode;
import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.PaymentPage;
import io.paymesh.net.ApiRequestor;
import java.util.LinkedHashMap;
import java.util.Map;

/** Payment pages ({@code /v1/payment_pages}): public pages with one or more things to pay for. */
public final class PaymentPageService extends BaseService {
  public PaymentPageService(ApiRequestor requestor) {
    super(requestor);
  }

  /**
   * {@code {title, currency, items, description, slug, customer_fields, fields, button_text, success_message, theme_color,
   * allow_coupons, allowed_methods, return_url, metadata, expires_at}}; the first three are required. {@code allow_coupons}
   * {@code true} asks for a discount code: one of the account's coupons whose {@code applies_to} lists
   * {@code payment_pages}. Each of {@code items} is
   * {@code {name, amount, description, amount_type, min_amount, max_amount, required, max_quantity, stock}} (no
   * {@code stock} means no limit), {@code customer_fields} sets {@code name}, {@code email} and {@code phone} to
   * {@code required}, {@code optional} or {@code off}, and each of {@code fields}, your own questions, is
   * {@code {key, label, type, required, options}}.
   */
  public PaymentPage create(Map<String, Object> params) {
    return create(params, RequestOptions.NONE);
  }

  public PaymentPage create(Map<String, Object> params, RequestOptions opts) {
    return request("POST", "/v1/payment_pages", params, opts, PaymentPage.class);
  }

  public PaymentPage retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  /** {@code expand("qr_code")} adds a QR code of the page's address as an SVG image. */
  public PaymentPage retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/payment_pages/%s", id), null, opts, PaymentPage.class);
  }

  /** Filter: {@code status} (active, inactive, expired). */
  public PagedList<PaymentPage> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<PaymentPage> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/payment_pages", params, opts, PaymentPage.class);
  }

  /**
   * Takes what {@link #create} takes, except {@code currency}. Absent keys are kept, an empty text clears an optional one
   * and {@code expires_at} mapped to {@code null} removes the expiry. {@code items} and {@code fields} replace the whole
   * list (an empty {@code fields} removes every question): an item sent with its {@code id} keeps its sales, one without
   * is new, and one left out is no longer offered. {@code allow_coupons} {@code false} stops asking for a discount code.
   * Customers who already continued to the payment keep what they chose.
   */
  public PaymentPage update(String id, Map<String, Object> params) {
    return update(id, params, RequestOptions.NONE);
  }

  public PaymentPage update(String id, Map<String, Object> params, RequestOptions opts) {
    if (params != null && params.containsKey("expires_at") && params.get("expires_at") == null) {
      params = new LinkedHashMap<>(params);
      params.put("expires_at", NullNode.getInstance()); // null values are left out
    }
    return request("PATCH", path("/v1/payment_pages/%s", id), params, opts, PaymentPage.class);
  }

  /** Opens a deactivated page again. */
  public PaymentPage activate(String id) {
    return activate(id, RequestOptions.NONE);
  }

  public PaymentPage activate(String id, RequestOptions opts) {
    return request("POST", path("/v1/payment_pages/%s/activate", id), null, opts, PaymentPage.class);
  }

  /** Closes the page. A payment already waiting for the customer may still complete. */
  public PaymentPage deactivate(String id) {
    return deactivate(id, RequestOptions.NONE);
  }

  public PaymentPage deactivate(String id, RequestOptions opts) {
    return request("POST", path("/v1/payment_pages/%s/deactivate", id), null, opts, PaymentPage.class);
  }
}

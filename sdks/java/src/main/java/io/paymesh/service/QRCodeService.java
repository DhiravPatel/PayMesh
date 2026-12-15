package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.QRCode;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/** UPI QR codes ({@code /v1/qr_codes}) customers scan to pay. Each payment is a payment with {@code qr_code_id}. */
public final class QRCodeService extends BaseService {
  public QRCodeService(ApiRequestor requestor) {
    super(requestor);
  }

  /**
   * {@code {currency, usage, amount, name, description, reference, customer_id, connection_id, expires_at, metadata}}; only
   * {@code currency} is required. {@code usage} is {@code multiple_use} by default; {@code amount} (minor units) is needed for
   * {@code single_use}, and without it a {@code multiple_use} code lets the customer type the amount. The code is usually
   * {@code active} in the answer, {@code creating} for a minute or two when the provider did not answer, and {@code failed} when the
   * provider refused it.
   */
  public QRCode create(Map<String, Object> params) {
    return create(params, RequestOptions.NONE);
  }

  public QRCode create(Map<String, Object> params, RequestOptions opts) {
    return request("POST", "/v1/qr_codes", params, opts, QRCode.class);
  }

  /** With the image of the code: {@code svg} when PayMesh can draw it, {@code image_url} when the provider hosts it. */
  public QRCode retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public QRCode retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/qr_codes/%s", id), null, opts, QRCode.class);
  }

  /**
   * Newest first, without {@code svg}. Filters: {@code status} (creating, active, closed, failed), {@code usage} (single_use,
   * multiple_use) and {@code reference}. {@code params} may be null.
   */
  public PagedList<QRCode> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<QRCode> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/qr_codes", params, opts, QRCode.class);
  }

  /** The code takes no more payments. Closing a closed or failed code changes nothing; a code still {@code creating} cannot be closed (409). */
  public QRCode close(String id) {
    return close(id, RequestOptions.NONE);
  }

  public QRCode close(String id, RequestOptions opts) {
    return request("POST", path("/v1/qr_codes/%s/close", id), null, opts, QRCode.class);
  }

  /**
   * Test mode only: pays a sandbox code as a customer scanning it would. {@code {amount}} (minor units) is needed for a code without a
   * fixed amount; {@code params} may be null otherwise. Returns the code; the payment arrives through the sandbox's webhook.
   */
  public QRCode testPayment(String id, Map<String, Object> params) {
    return testPayment(id, params, RequestOptions.NONE);
  }

  public QRCode testPayment(String id, Map<String, Object> params, RequestOptions opts) {
    return request("POST", path("/v1/qr_codes/%s/test_payment", id), params, opts, QRCode.class);
  }
}

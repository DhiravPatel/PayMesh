package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Invoice;
import io.paymesh.net.ApiRequestor;
import java.util.Collections;
import java.util.Map;

/** Tax invoices of payments and credit notes. Prices include tax. */
public final class InvoiceService extends BaseService {
  public InvoiceService(ApiRequestor requestor) {
    super(requestor);
  }

  /** Issues the invoice of a succeeded payment now. {@code params} may be null. */
  public Invoice create(String paymentId, Map<String, Object> params) {
    return create(paymentId, params, RequestOptions.NONE);
  }

  public Invoice create(String paymentId, Map<String, Object> params, RequestOptions opts) {
    Object body = params == null ? Collections.emptyMap() : params;
    return request("POST", path("/v1/payments/%s/invoice", paymentId), body, opts, Invoice.class);
  }

  public Invoice retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  /** {@code expand("customer_pii")} unmasks the buyer (scope customers:read_pii). */
  public Invoice retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/invoices/%s", id), null, opts, Invoice.class);
  }

  public PagedList<Invoice> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<Invoice> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/invoices", params, opts, Invoice.class);
  }

  /** For money returned outside PayMesh ({@code amount}, {@code reason}); refunds get their credit notes automatically. */
  public Invoice createCreditNote(String id, Map<String, Object> params) {
    return createCreditNote(id, params, RequestOptions.NONE);
  }

  public Invoice createCreditNote(String id, Map<String, Object> params, RequestOptions opts) {
    return request("POST", path("/v1/invoices/%s/credit_notes", id), params, opts, Invoice.class);
  }
}

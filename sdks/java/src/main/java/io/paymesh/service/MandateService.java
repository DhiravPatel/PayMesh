package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Mandate;
import io.paymesh.model.Payment;
import io.paymesh.net.ApiRequestor;
import io.paymesh.param.MandateCreateParams;
import java.util.LinkedHashMap;
import java.util.Map;

/** Recurring mandates (spec 04 §4.8). */
public final class MandateService extends BaseService {
  public MandateService(ApiRequestor requestor) {
    super(requestor);
  }

  public Mandate create(MandateCreateParams params) {
    return create(params, RequestOptions.NONE);
  }

  public Mandate create(MandateCreateParams params, RequestOptions opts) {
    return request("POST", "/v1/mandates", params, opts, Mandate.class);
  }

  public Mandate retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public Mandate retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/mandates/%s", id), null, opts, Mandate.class);
  }

  public PagedList<Mandate> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<Mandate> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/mandates", params, opts, Mandate.class);
  }

  /** Creates a mandate payment: {@code POST /v1/mandates/{id}/executions}. */
  public Payment createExecution(String id, long amount, String debitAt, String orderId) {
    return createExecution(id, amount, debitAt, orderId, RequestOptions.NONE);
  }

  public Payment createExecution(String id, long amount, String debitAt, String orderId, RequestOptions opts) {
    Map<String, Object> body = new LinkedHashMap<>();
    body.put("amount", amount);
    if (debitAt != null) {
      body.put("debit_at", debitAt);
    }
    body.put("order_id", orderId);
    return createExecution(id, body, opts);
  }

  /**
   * {@code {amount, order_id, debit_at, transfers}}; the first two are required. {@code transfers}, a list of
   * {@link io.paymesh.model.TransferPlanItem}, splits this debit once it is captured.
   */
  public Payment createExecution(String id, Map<String, Object> params) {
    return createExecution(id, params, RequestOptions.NONE);
  }

  public Payment createExecution(String id, Map<String, Object> params, RequestOptions opts) {
    return request("POST", path("/v1/mandates/%s/executions", id), params, opts, Payment.class);
  }

  public Mandate pause(String id) {
    return request("POST", path("/v1/mandates/%s/pause", id), null, RequestOptions.NONE, Mandate.class);
  }

  public Mandate pause(String id, RequestOptions opts) {
    return request("POST", path("/v1/mandates/%s/pause", id), null, opts, Mandate.class);
  }

  public Mandate resume(String id) {
    return resume(id, RequestOptions.NONE);
  }

  public Mandate resume(String id, RequestOptions opts) {
    return request("POST", path("/v1/mandates/%s/resume", id), null, opts, Mandate.class);
  }

  public Mandate revoke(String id) {
    return revoke(id, RequestOptions.NONE);
  }

  public Mandate revoke(String id, RequestOptions opts) {
    return request("POST", path("/v1/mandates/%s/revoke", id), null, opts, Mandate.class);
  }
}

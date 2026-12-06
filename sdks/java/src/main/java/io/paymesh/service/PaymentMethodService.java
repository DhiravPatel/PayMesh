package io.paymesh.service;

import io.paymesh.RequestOptions;
import io.paymesh.model.PayMeshObject;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/** Method availability: {@code GET /v1/payment_methods?currency=&amount=&type=}. */
public final class PaymentMethodService extends BaseService {
  public PaymentMethodService(ApiRequestor requestor) {
    super(requestor);
  }

  public PayMeshObject list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PayMeshObject list(Map<String, Object> params, RequestOptions opts) {
    return requestObject("GET", "/v1/payment_methods", params, opts);
  }
}

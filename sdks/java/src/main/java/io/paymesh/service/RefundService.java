package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Refund;
import io.paymesh.model.RefundTransferReversal;
import io.paymesh.net.ApiRequestor;
import io.paymesh.param.RefundCreateParams;
import java.util.Map;

/** Refunds (spec 04 §4.5). */
public final class RefundService extends BaseService {
  public RefundService(ApiRequestor requestor) {
    super(requestor);
  }

  public Refund create(RefundCreateParams params) {
    return create(params, RequestOptions.NONE);
  }

  public Refund create(RefundCreateParams params, RequestOptions opts) {
    if (!params.toMap().containsKey("payment_id")) {
      throw new IllegalArgumentException("payment_id is required");
    }
    return request("POST", "/v1/refunds", params, opts, Refund.class);
  }

  public Refund retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public Refund retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/refunds/%s", id), null, opts, Refund.class);
  }

  public PagedList<Refund> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<Refund> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/refunds", params, opts, Refund.class);
  }

  public Refund sync(String id) {
    return sync(id, RequestOptions.NONE);
  }

  public Refund sync(String id, RequestOptions opts) {
    return request("POST", path("/v1/refunds/%s/sync", id), null, opts, Refund.class);
  }

  public Refund cancel(String id) {
    return cancel(id, RequestOptions.NONE);
  }

  public Refund cancel(String id, RequestOptions opts) {
    return request("POST", path("/v1/refunds/%s/cancel", id), null, opts, Refund.class);
  }

  /**
   * How a refund created with {@code reverse_transfers} took the payment's transfers back: {@code pending}, {@code reversing},
   * {@code done} ({@code reversal_ids}), {@code failed} ({@code failure_message}) or {@code skipped}. 404 for a refund without
   * {@code reverse_transfers}.
   */
  public RefundTransferReversal transferReversal(String id) {
    return transferReversal(id, RequestOptions.NONE);
  }

  public RefundTransferReversal transferReversal(String id, RequestOptions opts) {
    return request("GET", path("/v1/refunds/%s/transfer_reversal", id), null, opts, RefundTransferReversal.class);
  }
}

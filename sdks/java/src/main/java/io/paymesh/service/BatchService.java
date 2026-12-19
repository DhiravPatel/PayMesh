package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.Batch;
import io.paymesh.model.BatchRow;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/** Batches ({@code /v1/batches}): many payment links or refunds at once. */
public final class BatchService extends BaseService {
  public BatchService(ApiRequestor requestor) {
    super(requestor);
  }

  /**
   * {@code {type, rows, name}}: up to 1,000 rows in a request of at most 256 KiB, made one after the other in the background. For {@code type}
   * {@code payment_links} a row is what {@link PaymentLinkService#create} takes; for {@code refunds} it is
   * {@code {payment_id or order_id, amount, currency, reason, speed, refund_reference, metadata, reverse_transfers}}. Every row is checked first: if any
   * has a mistake, nothing is made and {@link io.paymesh.exception.PayMeshException#getDetails()} lists them in {@code rows}.
   */
  public Batch create(Map<String, Object> params) {
    return create(params, RequestOptions.NONE);
  }

  public Batch create(Map<String, Object> params, RequestOptions opts) {
    return request("POST", "/v1/batches", params, opts, Batch.class);
  }

  public Batch retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public Batch retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/batches/%s", id), null, opts, Batch.class);
  }

  /** Newest first. Filters: {@code type} (payment_links, refunds) and {@code status} (pending, running, completed, cancelled). */
  public PagedList<Batch> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<Batch> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/batches", params, opts, Batch.class);
  }

  /** In the order of the request. Filter: {@code status} (pending, created, failed, skipped). {@code params} may be null. */
  public PagedList<BatchRow> listRows(String id, Map<String, Object> params) {
    return listRows(id, params, RequestOptions.NONE);
  }

  public PagedList<BatchRow> listRows(String id, Map<String, Object> params, RequestOptions opts) {
    return list(path("/v1/batches/%s/rows", id), params, opts, BatchRow.class);
  }

  /** Skips the rows not made yet. What was made stays. */
  public Batch cancel(String id) {
    return cancel(id, RequestOptions.NONE);
  }

  public Batch cancel(String id, RequestOptions opts) {
    return request("POST", path("/v1/batches/%s/cancel", id), null, opts, Batch.class);
  }
}

package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.TransferRecipient;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/**
 * Transfer recipients ({@code /v1/transfer_recipients}): accounts at the provider that payments can be transferred to, such as
 * Razorpay Route linked accounts. Adding, enabling, disabling or renaming one needs {@code connections:write}.
 */
public final class TransferRecipientService extends BaseService {
  public TransferRecipientService(ApiRequestor requestor) {
    super(requestor);
  }

  /**
   * {@code {provider_account_id, name, reference, connection_id, metadata}}: {@code provider_account_id} (e.g. Razorpay's {@code
   * acc_...}) and {@code name} are required. {@code connection_id} is by default the first active connection, in routing order,
   * whose provider makes transfers.
   */
  public TransferRecipient create(Map<String, Object> params) {
    return create(params, RequestOptions.NONE);
  }

  public TransferRecipient create(Map<String, Object> params, RequestOptions opts) {
    return request("POST", "/v1/transfer_recipients", params, opts, TransferRecipient.class);
  }

  public TransferRecipient retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public TransferRecipient retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/transfer_recipients/%s", id), null, opts, TransferRecipient.class);
  }

  /** Newest first. Filters: {@code status} (active, disabled) and {@code reference}. {@code params} may be null. */
  public PagedList<TransferRecipient> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<TransferRecipient> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/transfer_recipients", params, opts, TransferRecipient.class);
  }

  /**
   * {@code {name, status, metadata}}, all optional: renames it, changes its metadata, or disables it ({@code status} {@code
   * disabled}: no new transfers) and enables it again ({@code active}).
   */
  public TransferRecipient update(String id, Map<String, Object> params) {
    return update(id, params, RequestOptions.NONE);
  }

  public TransferRecipient update(String id, Map<String, Object> params, RequestOptions opts) {
    return request("PATCH", path("/v1/transfer_recipients/%s", id), params, opts, TransferRecipient.class);
  }
}

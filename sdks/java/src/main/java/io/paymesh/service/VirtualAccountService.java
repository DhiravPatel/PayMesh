package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.VirtualAccount;
import io.paymesh.net.ApiRequestor;
import java.util.Map;

/**
 * Virtual accounts ({@code /v1/virtual_accounts}): bank account numbers (with IFSC) and UPI IDs customers pay into. Each credit
 * is a payment with {@code virtual_account_id}.
 */
public final class VirtualAccountService extends BaseService {
  public VirtualAccountService(ApiRequestor requestor) {
    super(requestor);
  }

  /**
   * {@code {receivers, currency, name, description, reference, customer_id, connection_id, expires_at, metadata}}; all optional,
   * so {@code params} may be null. {@code receivers} is {@code ["bank_account"]} by default, or {@code vpa}, or both. The account
   * is usually {@code active} in the answer, {@code creating} for a minute or two when the provider did not answer, and {@code
   * failed} when the provider refused it.
   */
  public VirtualAccount create(Map<String, Object> params) {
    return create(params, RequestOptions.NONE);
  }

  public VirtualAccount create(Map<String, Object> params, RequestOptions opts) {
    return request("POST", "/v1/virtual_accounts", params, opts, VirtualAccount.class);
  }

  public VirtualAccount retrieve(String id) {
    return retrieve(id, RequestOptions.NONE);
  }

  public VirtualAccount retrieve(String id, RequestOptions opts) {
    return request("GET", path("/v1/virtual_accounts/%s", id), null, opts, VirtualAccount.class);
  }

  /**
   * Newest first. Filters: {@code status} (creating, active, closed, failed), {@code customer_id} and {@code reference}. {@code
   * params} may be null.
   */
  public PagedList<VirtualAccount> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<VirtualAccount> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/virtual_accounts", params, opts, VirtualAccount.class);
  }

  /**
   * The account takes no more money; the provider returns later transfers to the payer. Closing a closed or failed account changes
   * nothing; an account still {@code creating} cannot be closed (409).
   */
  public VirtualAccount close(String id) {
    return close(id, RequestOptions.NONE);
  }

  public VirtualAccount close(String id, RequestOptions opts) {
    return request("POST", path("/v1/virtual_accounts/%s/close", id), null, opts, VirtualAccount.class);
  }

  /**
   * Test mode only: sends money to a sandbox account as a customer's bank would. {@code {amount, mode}}: {@code amount} (minor
   * units) is required; {@code mode} is {@code NEFT} (the default), {@code RTGS}, {@code IMPS}, or {@code UPI} for an account with
   * a UPI ID. Returns the account; the credit arrives as a payment through the sandbox's webhook.
   */
  public VirtualAccount testTransfer(String id, Map<String, Object> params) {
    return testTransfer(id, params, RequestOptions.NONE);
  }

  public VirtualAccount testTransfer(String id, Map<String, Object> params, RequestOptions opts) {
    return request("POST", path("/v1/virtual_accounts/%s/test_transfer", id), params, opts, VirtualAccount.class);
  }
}

package io.paymesh.service;

import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.CustomerPortalSession;
import io.paymesh.net.ApiRequestor;
import io.paymesh.param.CustomerPortalSessionCreateParams;
import java.util.Map;

/**
 * Customer portal sessions (scope {@code customers:write}): a link for a "Manage billing" button. Send the customer
 * to {@code url}, which only the create response carries.
 */
public final class CustomerPortalSessionService extends BaseService {
  public CustomerPortalSessionService(ApiRequestor requestor) {
    super(requestor);
  }

  public CustomerPortalSession create(CustomerPortalSessionCreateParams params) {
    return create(params, RequestOptions.NONE);
  }

  public CustomerPortalSession create(CustomerPortalSessionCreateParams params, RequestOptions opts) {
    return request("POST", "/v1/customer_portal/sessions", params, opts, CustomerPortalSession.class);
  }

  /**
   * A customer's portal links, newest first, without their secrets (scope {@code customers:read}). Params:
   * {@code customer} (required), {@code status} ({@code "open"} for links that still work), {@code limit},
   * {@code starting_after}.
   */
  public PagedList<CustomerPortalSession> list(Map<String, Object> params) {
    return list(params, RequestOptions.NONE);
  }

  public PagedList<CustomerPortalSession> list(Map<String, Object> params, RequestOptions opts) {
    return list("/v1/customer_portal/sessions", params, opts, CustomerPortalSession.class);
  }

  /** The link stops working at once. */
  public CustomerPortalSession expire(String id) {
    return expire(id, RequestOptions.NONE);
  }

  public CustomerPortalSession expire(String id, RequestOptions opts) {
    return request("POST", path("/v1/customer_portal/sessions/%s/expire", id), null, opts, CustomerPortalSession.class);
  }
}

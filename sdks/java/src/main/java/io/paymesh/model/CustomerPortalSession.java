package io.paymesh.model;

/**
 * A link to one customer's portal ({@code cps_...}), where they see their subscriptions, payments and invoices and
 * remove saved payment methods. {@link #getUrl()} holds the link's secret and is present only in the create response.
 */
public class CustomerPortalSession extends ApiResource {
  private String id;
  private String object;
  private String customerId;
  private String url;
  private String returnUrl;
  private String expiresAt;
  private String revokedAt;
  private boolean livemode;
  private String createdAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getCustomerId() {
    return customerId;
  }

  /** The portal link; only present in the create response (only a hash of its secret is stored). */
  public String getUrl() {
    return url;
  }

  public String getReturnUrl() {
    return returnUrl;
  }

  public String getExpiresAt() {
    return expiresAt;
  }

  /** Set once the session was expired; {@code null} otherwise. */
  public String getRevokedAt() {
    return revokedAt;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }
}

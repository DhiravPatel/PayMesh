package io.paymesh.model;

/**
 * A link to one customer's portal ({@code cps_...}), where they see their subscriptions, payments and invoices and
 * remove saved payment methods (and, when allowed, update their details). {@link #getUrl()} holds the link's secret and is present only in the create response.
 */
public class CustomerPortalSession extends ApiResource {
  private String id;
  private String object;
  private String customerId;
  private String url;
  private String returnUrl;
  private String expiresAt;
  private String revokedAt;
  private String status;
  private boolean allowDetailsUpdate;
  private String lastUsedAt;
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

  /** {@code open}, {@code expired} or {@code revoked}. */
  public String getStatus() {
    return status;
  }

  /** Whether the customer may change their name, e-mail, phone, tax number and billing address on the page. */
  public boolean isAllowDetailsUpdate() {
    return allowDetailsUpdate;
  }

  /** When the customer last opened the link; {@code null} if never. */
  public String getLastUsedAt() {
    return lastUsedAt;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }
}

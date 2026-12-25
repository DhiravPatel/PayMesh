package io.paymesh.model;

/** A mandate move waiting for the customer's approval. Until then the subscription debits its current mandate. */
public final class SubscriptionPendingMandate {
  private String id;
  private String approveBy;
  private String checkoutUrl;

  public String getId() {
    return id;
  }

  /** The move is dropped if the customer has not approved the mandate by then. */
  public String getApproveBy() {
    return approveBy;
  }

  /** Page where the customer approves the mandate. Returned for one subscription; null otherwise. */
  public String getCheckoutUrl() {
    return checkoutUrl;
  }
}

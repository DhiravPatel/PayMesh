package io.paymesh.model;

import java.util.List;

/** The answer of refunding the credit an ended subscription had left. */
public final class SubscriptionCreditRefund {
  private String object;
  private String subscriptionId;
  private long amount;
  private String currency;
  private List<Refund> refunds;
  private long refundableCredit;

  public String getObject() {
    return object;
  }

  public String getSubscriptionId() {
    return subscriptionId;
  }

  /** What the refunds pay back, in minor units. */
  public long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  public List<Refund> getRefunds() {
    return refunds;
  }

  /** The credit still left to refund. */
  public long getRefundableCredit() {
    return refundableCredit;
  }
}

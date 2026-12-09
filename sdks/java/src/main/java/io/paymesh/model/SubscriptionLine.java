package io.paymesh.model;

/** One part of a subscription payment. A credit is negative. */
public final class SubscriptionLine {
  private String description;
  private Long amount;
  private String periodStart;
  private String periodEnd;

  public String getDescription() {
    return description;
  }

  public Long getAmount() {
    return amount;
  }

  public String getPeriodStart() {
    return periodStart;
  }

  /** Exclusive. */
  public String getPeriodEnd() {
    return periodEnd;
  }
}

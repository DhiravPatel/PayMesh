package io.paymesh.model;

import java.util.List;

/** What a change of plan with proration would add to the next payment. */
public class PlanChangePreview extends ApiResource {
  private String object;
  private String planId;
  private List<SubscriptionLine> proration;
  private Long prorationAmount;
  private Long nextPaymentAmount;
  private String currency;
  private String nextBillingAt;
  private String frequency;

  public String getObject() {
    return object;
  }

  public String getPlanId() {
    return planId;
  }

  /** The credit for the unused time and the charge for the rest of the period; empty when no period is running. */
  public List<SubscriptionLine> getProration() {
    return proration;
  }

  /** Negative: a credit. */
  public Long getProrationAmount() {
    return prorationAmount;
  }

  public Long getNextPaymentAmount() {
    return nextPaymentAmount;
  }

  public String getCurrency() {
    return currency;
  }

  public String getNextBillingAt() {
    return nextBillingAt;
  }

  /** The frequency after the change; another one starts a new schedule at the next billing date, without proration. */
  public String getFrequency() {
    return frequency;
  }
}

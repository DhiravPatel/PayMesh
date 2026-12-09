package io.paymesh.model;

import java.util.List;

/** One billed period of a subscription. */
public class SubscriptionCharge extends ApiResource {
  private String id;
  private String object;
  private String subscriptionId;
  private String planId;
  private Integer cycle;
  private String periodStart;
  private String periodEnd;
  private Long amount;
  private String currency;
  private List<SubscriptionLine> lines;
  private String status;
  private Integer attempts;
  private String nextAttemptAt;
  private String paymentId;
  private String duplicatePaymentId;
  private String payUrl;
  private String failureCode;
  private String failureMessage;
  private String paidAt;
  private boolean livemode;
  private String createdAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getSubscriptionId() {
    return subscriptionId;
  }

  public String getPlanId() {
    return planId;
  }

  public Integer getCycle() {
    return cycle;
  }

  public String getPeriodStart() {
    return periodStart;
  }

  public String getPeriodEnd() {
    return periodEnd;
  }

  /** 0: a credit paid it; it is paid with no payment ID. */
  public Long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  /** Add up to the amount: the plan, and what plan changes owe or credit. Empty for older charges. */
  public List<SubscriptionLine> getLines() {
    return lines;
  }

  public String getStatus() {
    return status;
  }

  public Integer getAttempts() {
    return attempts;
  }

  public String getNextAttemptAt() {
    return nextAttemptAt;
  }

  public String getPaymentId() {
    return paymentId;
  }

  public String getDuplicatePaymentId() {
    return duplicatePaymentId;
  }

  /** A page where the customer can pay this failed charge now. */
  public String getPayUrl() {
    return payUrl;
  }

  public String getFailureCode() {
    return failureCode;
  }

  public String getFailureMessage() {
    return failureMessage;
  }

  public String getPaidAt() {
    return paidAt;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }
}

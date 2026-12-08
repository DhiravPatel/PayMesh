package io.paymesh.model;

/** A recurring mandate (spec 04 §4.8). */
public class Mandate extends ApiResource {
  private String id;
  private String object;
  private String customerId;
  private String connectionId;
  private String provider;
  private PaymentMethod method;
  private MandateStatus status;
  private String amountRule;
  private Long maxAmount;
  private String currency;
  private String frequency;
  private String startAt;
  private String endAt;
  private String providerMandateId;
  private NextAction nextAction;
  private String checkoutUrl;
  private String approveBy;
  private String revokeRequestedAt;
  private String failureCode;
  private String failureMessage;
  private String createdAt;
  private boolean livemode;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getCustomerId() {
    return customerId;
  }

  public String getConnectionId() {
    return connectionId;
  }

  public String getProvider() {
    return provider;
  }

  public PaymentMethod getMethod() {
    return method;
  }

  public MandateStatus getStatus() {
    return status;
  }

  public String getAmountRule() {
    return amountRule;
  }

  public Long getMaxAmount() {
    return maxAmount;
  }

  public String getCurrency() {
    return currency;
  }

  public String getFrequency() {
    return frequency;
  }

  public String getStartAt() {
    return startAt;
  }

  public String getEndAt() {
    return endAt;
  }

  public String getProviderMandateId() {
    return providerMandateId;
  }

  public NextAction getNextAction() {
    return nextAction;
  }

  /** Page where the customer approves the mandate. */
  public String getCheckoutUrl() {
    return checkoutUrl;
  }

  /** Set while the provider has not confirmed a revocation yet. */
  public String getRevokeRequestedAt() {
    return revokeRequestedAt;
  }

  /** Until then the customer can start the approval again. */
  public String getApproveBy() {
    return approveBy;
  }

  public String getFailureCode() {
    return failureCode;
  }

  public String getFailureMessage() {
    return failureMessage;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public boolean isLivemode() {
    return livemode;
  }
}

package io.paymesh.model;

import java.util.List;
import java.util.Map;

/** A customer who is billed for a plan on a schedule. */
public class Subscription extends ApiResource {
  private String id;
  private String object;
  private String customerId;
  private String planId;
  private String planName;
  private String mandateId;
  private String status;
  private Long amount;
  private String currency;
  private String frequency;
  private String startAt;
  private Integer trialDays;
  private String currentPeriodStart;
  private String currentPeriodEnd;
  private String nextBillingAt;
  private Integer totalCycles;
  private Integer cycles;
  private boolean cancelAtPeriodEnd;
  private String cancelledAt;
  private String cancellationReason;
  private String pauseReason;
  private boolean notifyCustomer;
  private String checkoutUrl;
  private String manageUrl;
  private Long pendingAmount;
  private List<SubscriptionLine> pendingLines;
  private long refundableCredit;
  private String couponId;
  private Integer couponPeriodsLeft;
  private List<TransferPlanItem> transfers;
  private SubscriptionPendingMandate pendingMandate;
  private Map<String, String> metadata;
  private boolean livemode;
  private String createdAt;
  private String updatedAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getCustomerId() {
    return customerId;
  }

  public String getPlanId() {
    return planId;
  }

  public String getPlanName() {
    return planName;
  }

  public String getMandateId() {
    return mandateId;
  }

  public String getStatus() {
    return status;
  }

  public Long getAmount() {
    return amount;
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

  public Integer getTrialDays() {
    return trialDays;
  }

  public String getCurrentPeriodStart() {
    return currentPeriodStart;
  }

  public String getCurrentPeriodEnd() {
    return currentPeriodEnd;
  }

  public String getNextBillingAt() {
    return nextBillingAt;
  }

  public Integer getTotalCycles() {
    return totalCycles;
  }

  public Integer getCycles() {
    return cycles;
  }

  public boolean isCancelAtPeriodEnd() {
    return cancelAtPeriodEnd;
  }

  public String getCancelledAt() {
    return cancelledAt;
  }

  public String getCancellationReason() {
    return cancellationReason;
  }

  public String getPauseReason() {
    return pauseReason;
  }

  public boolean isNotifyCustomer() {
    return notifyCustomer;
  }

  public String getCheckoutUrl() {
    return checkoutUrl;
  }

  /** The customer's page: payments, pay a failed one, cancel. */
  public String getManageUrl() {
    return manageUrl;
  }

  /** Added to the next payment by prorated plan changes. Negative: a credit, which carries over. */
  public Long getPendingAmount() {
    return pendingAmount;
  }

  /** The credit an ended subscription had left that is not refunded yet; 0 while it lives. */
  public long getRefundableCredit() {
    return refundableCredit;
  }

  /** Why: they add up to the pending amount. */
  public List<SubscriptionLine> getPendingLines() {
    return pendingLines;
  }

  /** The coupon that reduces the next payments, or null. */
  public String getCouponId() {
    return couponId;
  }

  /** Payments the coupon still reduces; null with a coupon: all of them. */
  public Integer getCouponPeriodsLeft() {
    return couponPeriodsLeft;
  }

  /** Splits every payment; null without a plan. */
  public List<TransferPlanItem> getTransfers() {
    return transfers;
  }

  /** The mandate the subscription moves to once the customer approves it; null when no move is waiting. */
  public SubscriptionPendingMandate getPendingMandate() {
    return pendingMandate;
  }

  public Map<String, String> getMetadata() {
    return metadata;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public String getUpdatedAt() {
    return updatedAt;
  }
}

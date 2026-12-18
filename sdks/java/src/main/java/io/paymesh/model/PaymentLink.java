package io.paymesh.model;

import java.util.List;

/** A payment link (spec 04 §4.7). */
public class PaymentLink extends ApiResource {
  private String id;
  private String object;
  private String url;
  private Long amount;
  private String currency;
  private String description;
  private String status;
  private Boolean active;
  private String expiresAt;
  private Integer maxUses;
  private String emailedAt;
  private String createdAt;
  private boolean livemode;
  private String reference;
  private boolean acceptPartial;
  private Long minPartialAmount;
  private Long amountPaid;
  private Long amountDue;
  private List<Integer> reminderDays;
  private boolean remindBeforeExpiry;
  private String nextReminderAt;
  private Integer remindersSent;
  private PaymentLinkAmountType amountType;
  private Long minAmount;
  private Long maxAmount;
  private List<Long> presets;
  private List<TransferPlanItem> transfers;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getUrl() {
    return url;
  }

  public Long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  public String getDescription() {
    return description;
  }

  public String getStatus() {
    return status;
  }

  public Boolean getActive() {
    return active;
  }

  public String getExpiresAt() {
    return expiresAt;
  }

  public Integer getMaxUses() {
    return maxUses;
  }

  /** When the link was last e-mailed to the customer. */
  public String getEmailedAt() {
    return emailedAt;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public boolean isLivemode() {
    return livemode;
  }

  /** Your own reference, such as an invoice number; unique among your links in the environment. Null when none. */
  public String getReference() {
    return reference;
  }

  /** {@code true} when the customer chooses how much to pay, until {@link #getAmount()} is paid. */
  public boolean isAcceptPartial() {
    return acceptPartial;
  }

  /** The least one part may be, except the last; null when any amount is accepted. */
  public Long getMinPartialAmount() {
    return minPartialAmount;
  }

  /** What the link's successful payments add up to, refunds not deducted. */
  public Long getAmountPaid() {
    return amountPaid;
  }

  /** Links paid in parts only: {@code amount} less {@code amount_paid}, at least 0. Null for other links. */
  public Long getAmountDue() {
    return amountDue;
  }

  /** Days after creation on which an unpaid live link is e-mailed again; null when none. */
  public List<Integer> getReminderDays() {
    return reminderDays;
  }

  /** Whether an unpaid live link is e-mailed again a day before {@code expires_at}. */
  public boolean isRemindBeforeExpiry() {
    return remindBeforeExpiry;
  }

  /** When the next reminder is due; null when none is left. */
  public String getNextReminderAt() {
    return nextReminderAt;
  }

  public Integer getRemindersSent() {
    return remindersSent;
  }

  /** {@link PaymentLinkAmountType#CUSTOMER_CHOICE} when the customer chooses the amount ({@code amount} is then the suggestion). */
  public PaymentLinkAmountType getAmountType() {
    return amountType;
  }

  /** Customer-choice links: the least the customer may pay; null when there is no lower bound. */
  public Long getMinAmount() {
    return minAmount;
  }

  /** Customer-choice links: the most the customer may pay; null when there is no upper bound. */
  public Long getMaxAmount() {
    return maxAmount;
  }

  /** Customer-choice links: up to four amounts offered as buttons, smallest first; null when none. */
  public List<Long> getPresets() {
    return presets;
  }

  /** The link's split plan, passed to every payment made with it; null when it has none. */
  public List<TransferPlanItem> getTransfers() {
    return transfers;
  }
}

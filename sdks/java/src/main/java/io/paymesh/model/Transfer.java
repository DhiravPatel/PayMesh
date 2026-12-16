package io.paymesh.model;

import java.util.Map;

/** Part of a captured payment sent on to a recipient account at the same provider. */
public class Transfer extends ApiResource {
  private String id;
  private String object;
  private String paymentId;
  private String recipientId;
  private long amount;
  private String currency;
  private String status;
  private long amountReversed;
  private boolean onHold;
  private String holdUntil;
  private String settlementStatus;
  private String failureCode;
  private String failureMessage;
  private String description;
  private Map<String, String> metadata;
  private boolean livemode;
  private String createdAt;
  private String processedAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getPaymentId() {
    return paymentId;
  }

  public String getRecipientId() {
    return recipientId;
  }

  /** Minor units. */
  public long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  /**
   * {@code creating} until the provider confirms it (PayMesh looks for it and never sends it again), {@code pending}, {@code
   * processed}, {@code failed}, {@code partially_reversed} or {@code reversed}.
   */
  public String getStatus() {
    return status;
  }

  /** What was taken back, in minor units. */
  public long getAmountReversed() {
    return amountReversed;
  }

  /** Whether the provider holds the recipient's money until it is released. */
  public boolean isOnHold() {
    return onHold;
  }

  /** When the hold ends by itself; null when it lasts until released (or there is no hold). */
  public String getHoldUntil() {
    return holdUntil;
  }

  /** The provider's settlement status of the recipient's money (e.g. {@code pending}, {@code on_hold}, {@code settled}). */
  public String getSettlementStatus() {
    return settlementStatus;
  }

  /** Why a failed transfer failed, e.g. {@code provider_unconfirmed}. */
  public String getFailureCode() {
    return failureCode;
  }

  public String getFailureMessage() {
    return failureMessage;
  }

  public String getDescription() {
    return description;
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

  /** When the money reached the recipient's account. */
  public String getProcessedAt() {
    return processedAt;
  }
}

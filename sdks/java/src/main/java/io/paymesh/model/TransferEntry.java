package io.paymesh.model;

/** One movement of a recipient's money: a line of their statement. */
public class TransferEntry extends ApiResource {
  private String id;
  private String object;
  private String type;
  private String recipientId;
  private String transferId;
  private String paymentId;
  private String orderId;
  private String reversalId;
  private String refundId;
  private long amount;
  private String currency;
  private String description;
  private boolean livemode;
  private String createdAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /** {@code transfer} (it reached the recipient) or {@code reversal} (it was taken back). */
  public String getType() {
    return type;
  }

  public String getRecipientId() {
    return recipientId;
  }

  public String getTransferId() {
    return transferId;
  }

  public String getPaymentId() {
    return paymentId;
  }

  public String getOrderId() {
    return orderId;
  }

  /** Null for a reversal made in the provider's dashboard. */
  public String getReversalId() {
    return reversalId;
  }

  /** The refund that took it back ({@code reverse_transfers}), if any. */
  public String getRefundId() {
    return refundId;
  }

  /** Minor units; negative when taken back. */
  public long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  public String getDescription() {
    return description;
  }

  public boolean isLivemode() {
    return livemode;
  }

  /** When PayMesh recorded the movement. */
  public String getCreatedAt() {
    return createdAt;
  }
}

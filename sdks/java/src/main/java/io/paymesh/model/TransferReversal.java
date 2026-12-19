package io.paymesh.model;

/** Money taken back from a transfer's recipient. */
public class TransferReversal extends ApiResource {
  private String id;
  private String object;
  private String transferId;
  private long amount;
  private String status;
  private String failureMessage;
  private String refundId;
  private boolean livemode;
  private String createdAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getTransferId() {
    return transferId;
  }

  /** Minor units. */
  public long getAmount() {
    return amount;
  }

  /** {@code succeeded}, {@code failed} (the provider refused it), or {@code creating} when the provider did not answer. */
  public String getStatus() {
    return status;
  }

  /** Why a failed reversal failed, e.g. the recipient's balance is too low. */
  public String getFailureMessage() {
    return failureMessage;
  }

  /** The refund that took this back ({@code reverse_transfers}), if any. */
  public String getRefundId() {
    return refundId;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }
}

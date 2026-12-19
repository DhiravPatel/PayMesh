package io.paymesh.model;

import java.util.List;

/**
 * How a refund created with {@code reverse_transfers} took the payment's transfers back
 * ({@code GET /v1/refunds/{id}/transfer_reversal}).
 */
public class RefundTransferReversal extends ApiResource {
  private String object;
  private String refundId;
  private String paymentId;
  private String status;
  private List<String> reversalIds;
  private String failureMessage;
  private boolean livemode;
  private String createdAt;
  private String updatedAt;

  /** {@code refund_transfer_reversal}. */
  public String getObject() {
    return object;
  }

  public String getRefundId() {
    return refundId;
  }

  public String getPaymentId() {
    return paymentId;
  }

  /**
   * {@code pending} until the refund succeeds (nothing is taken back before); {@code reversing} while its reversals are being
   * made; {@code done} once every one succeeded (or nothing was left to take back); {@code failed} when one could not be made
   * ({@link #getFailureMessage()}; reverse the rest yourself); {@code skipped} when the refund did not succeed.
   */
  public String getStatus() {
    return status;
  }

  /** The reversals made ({@code xfrv_...}), one per transfer with something to give back. */
  public List<String> getReversalIds() {
    return reversalIds;
  }

  public String getFailureMessage() {
    return failureMessage;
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

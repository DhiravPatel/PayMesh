package io.paymesh.model;

import java.util.List;

/** The split plan of a payment and what became of it ({@code GET /v1/payments/{id}/transfer_plan}). */
public class TransferPlan extends ApiResource {
  private String object;
  private String paymentId;
  private String status;
  private List<TransferPlanItem> transfers;
  private List<String> transferIds;
  private String failureMessage;
  private boolean livemode;
  private String createdAt;
  private String updatedAt;

  /** {@code transfer_plan}. */
  public String getObject() {
    return object;
  }

  public String getPaymentId() {
    return paymentId;
  }

  /**
   * {@code pending} until the payment is captured; {@code done} once its transfers were made (see each transfer's own status);
   * {@code failed} when they could not be ({@link #getFailureMessage()}); {@code skipped} when the payment was not captured.
   */
  public String getStatus() {
    return status;
  }

  public List<TransferPlanItem> getTransfers() {
    return transfers;
  }

  /** The transfers made ({@code xfr_...}), once {@code done}. */
  public List<String> getTransferIds() {
    return transferIds;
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

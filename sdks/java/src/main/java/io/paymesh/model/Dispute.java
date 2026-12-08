package io.paymesh.model;

/** A dispute (spec 04 §4.9). */
public class Dispute extends ApiResource {
  private String id;
  private String object;
  private String paymentId;
  private String attemptId;
  private String connectionId;
  private String provider;
  private String providerDisputeId;
  private long amount;
  private String currency;
  private String reason;
  private String networkReasonCode;
  private DisputeStatus status;
  private String evidenceDueBy;
  private String evidenceSubmittedAt;
  private String closedAt;
  private String createdAt;
  private String updatedAt;
  private boolean livemode;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getPaymentId() {
    return paymentId;
  }

  public String getAttemptId() {
    return attemptId;
  }

  public String getConnectionId() {
    return connectionId;
  }

  public String getProvider() {
    return provider;
  }

  public String getProviderDisputeId() {
    return providerDisputeId;
  }

  public long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  public String getReason() {
    return reason;
  }

  public String getNetworkReasonCode() {
    return networkReasonCode;
  }

  public DisputeStatus getStatus() {
    return status;
  }

  public String getEvidenceDueBy() {
    return evidenceDueBy;
  }

  public String getEvidenceSubmittedAt() {
    return evidenceSubmittedAt;
  }

  public String getClosedAt() {
    return closedAt;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public String getUpdatedAt() {
    return updatedAt;
  }

  public boolean isLivemode() {
    return livemode;
  }
}

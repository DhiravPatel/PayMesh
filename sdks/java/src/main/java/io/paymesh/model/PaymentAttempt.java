package io.paymesh.model;

/** One provider attempt of a payment (expand[]=attempts). */
public class PaymentAttempt extends ApiResource {
  private String id;
  private String object;
  private Integer sequence;
  private String provider;
  private String connectionId;
  private String status;
  private String reachedProvider;
  private String reachedCustomer;
  private String failureCode;
  private String failureCategory;
  private String failoverReason;
  private Boolean threeDsRequested;
  private String reattemptReason;
  private String providerPaymentId;
  private String providerOrderId;
  private String providerReference;
  private String rrn;
  private String utr;
  private String arn;
  private String createdAt;
  private String requestSentAt;
  private String completedAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public Integer getSequence() {
    return sequence;
  }

  public String getProvider() {
    return provider;
  }

  public String getConnectionId() {
    return connectionId;
  }

  public String getStatus() {
    return status;
  }

  /** {@code yes|no|unknown}. */
  public String getReachedProvider() {
    return reachedProvider;
  }

  public String getReachedCustomer() {
    return reachedCustomer;
  }

  public String getFailureCode() {
    return failureCode;
  }

  public String getFailureCategory() {
    return failureCategory;
  }

  public String getFailoverReason() {
    return failoverReason;
  }

  /** Whether PayMesh asked the provider to run 3-D Secure on this attempt. */
  public Boolean getThreeDsRequested() {
    return threeDsRequested;
  }

  /** Set on a same-connection re-attempt that is not a failover ({@code authentication_required}). */
  public String getReattemptReason() {
    return reattemptReason;
  }

  public String getProviderPaymentId() {
    return providerPaymentId;
  }

  public String getProviderOrderId() {
    return providerOrderId;
  }

  public String getProviderReference() {
    return providerReference;
  }

  public String getRrn() {
    return rrn;
  }

  public String getUtr() {
    return utr;
  }

  public String getArn() {
    return arn;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public String getRequestSentAt() {
    return requestSentAt;
  }

  public String getCompletedAt() {
    return completedAt;
  }
}

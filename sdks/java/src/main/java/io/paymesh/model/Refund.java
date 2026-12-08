package io.paymesh.model;

import java.util.Map;

/** A refund (spec 04 §4.5). */
public class Refund extends ApiResource {
  private String id;
  private String object;
  private String paymentId;
  private long amount;
  private String currency;
  private RefundStatus status;
  private String provider;
  private String providerRefundId;
  private String providerPaymentId;
  private String speedRequested;
  private String speedProcessed;
  private String arn;
  private String utr;
  private String rrn;
  private String reason;
  private String refundReference;
  private String failureCode;
  private String origin;
  private Map<String, String> metadata;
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

  public long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  public RefundStatus getStatus() {
    return status;
  }

  public String getProvider() {
    return provider;
  }

  public String getProviderRefundId() {
    return providerRefundId;
  }

  public String getSpeedRequested() {
    return speedRequested;
  }

  public String getSpeedProcessed() {
    return speedProcessed;
  }

  public String getArn() {
    return arn;
  }

  public String getUtr() {
    return utr;
  }

  public String getRrn() {
    return rrn;
  }

  public String getReason() {
    return reason;
  }

  /** Set when the refund returns a duplicate charge. */
  public String getProviderPaymentId() {
    return providerPaymentId;
  }

  public String getRefundReference() {
    return refundReference;
  }

  public String getFailureCode() {
    return failureCode;
  }

  /** {@code merchant|provider_auto|duplicate_auto}. */
  public String getOrigin() {
    return origin;
  }

  public Map<String, String> getMetadata() {
    return metadata;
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

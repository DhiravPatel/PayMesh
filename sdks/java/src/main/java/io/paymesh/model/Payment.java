package io.paymesh.model;

import java.util.List;
import java.util.Map;

/** A payment (spec 04 §4.3.1). Never branch business logic on {@code provider}. */
public class Payment extends ApiResource {
  private String id;
  private String object;
  private String orderId;
  private long amount;
  private String currency;
  private PaymentStatus status;
  private boolean outcomeUncertain;
  private PaymentMethod paymentMethod;
  private String captureMethod;
  private String provider;
  private String connectionId;
  private NextAction nextAction;
  private String checkoutUrl;
  private String receiptUrl;
  private long amountCaptured;
  private long amountRefunded;
  private long amountCapturable;
  private long amountRefundPending;
  private String refundStatus;
  private boolean lateSuccess;
  private boolean captureFailed;
  private boolean duplicateDetected;
  private String failureCode;
  private String failureMessage;
  private String customerId;
  private String mandateId;
  private String checkoutSessionId;
  private String qrCodeId;
  private String virtualAccountId;
  private String description;
  private String returnUrl;
  private String expiresAt;
  private String createdAt;
  private String updatedAt;
  private boolean livemode;
  private Boolean simulated;
  private Map<String, String> metadata;
  private List<PaymentAttempt> attempts;
  private List<Refund> refunds;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getOrderId() {
    return orderId;
  }

  /** Amount in minor units. */
  public long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  /** Status; {@link PaymentStatus#UNKNOWN} for values newer than this SDK (raw value in getRawJson()). */
  public PaymentStatus getStatus() {
    return status;
  }

  public boolean isOutcomeUncertain() {
    return outcomeUncertain;
  }

  public PaymentMethod getPaymentMethod() {
    return paymentMethod;
  }

  public String getCaptureMethod() {
    return captureMethod;
  }

  public String getProvider() {
    return provider;
  }

  public String getConnectionId() {
    return connectionId;
  }

  /** Client action required while status is requires_customer_action, else null. */
  public NextAction getNextAction() {
    return nextAction;
  }

  public String getCheckoutUrl() {
    return checkoutUrl;
  }

  /** The customer's receipt page, once the payment has succeeded. */
  public String getReceiptUrl() {
    return receiptUrl;
  }

  public long getAmountCaptured() {
    return amountCaptured;
  }

  public long getAmountRefunded() {
    return amountRefunded;
  }

  public long getAmountCapturable() {
    return amountCapturable;
  }

  public long getAmountRefundPending() {
    return amountRefundPending;
  }

  public String getRefundStatus() {
    return refundStatus;
  }

  /** The provider took back a capture, so the money did not arrive. */
  public boolean isCaptureFailed() {
    return captureFailed;
  }

  public boolean isDuplicateDetected() {
    return duplicateDetected;
  }

  public boolean isLateSuccess() {
    return lateSuccess;
  }

  public String getFailureCode() {
    return failureCode;
  }

  public String getFailureMessage() {
    return failureMessage;
  }

  public String getCustomerId() {
    return customerId;
  }

  public String getMandateId() {
    return mandateId;
  }

  public String getCheckoutSessionId() {
    return checkoutSessionId;
  }

  /** The UPI QR code the customer paid with; the customer started the payment. */
  public String getQrCodeId() {
    return qrCodeId;
  }

  /** The virtual account the customer paid into (bank transfer or UPI); the customer started the payment. */
  public String getVirtualAccountId() {
    return virtualAccountId;
  }

  public String getDescription() {
    return description;
  }

  public String getReturnUrl() {
    return returnUrl;
  }

  public String getExpiresAt() {
    return expiresAt;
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

  public Boolean getSimulated() {
    return simulated;
  }

  public Map<String, String> getMetadata() {
    return metadata;
  }

  /** Present with expand[]=attempts. */
  public List<PaymentAttempt> getAttempts() {
    return attempts;
  }

  /** Present with expand[]=refunds. */
  public List<Refund> getRefunds() {
    return refunds;
  }
}

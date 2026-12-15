package io.paymesh.model;

import java.util.Map;

/** A UPI QR code that customers scan to pay. Its payments are payments with {@code qr_code_id}. */
public class QRCode extends ApiResource {
  private String id;
  private String object;
  private String status;
  private String usage;
  private Long amount;
  private String currency;
  private String name;
  private String description;
  private String reference;
  private String customerId;
  private String connectionId;
  private String provider;
  private String imageUrl;
  private String upiUri;
  private String svg;
  private String expiresAt;
  private String closeReason;
  private String closedAt;
  private String failureMessage;
  private int paymentsCount;
  private long amountReceived;
  private Map<String, String> metadata;
  private boolean livemode;
  private String createdAt;
  private String updatedAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /** {@code creating} until the provider confirms the code, {@code active}, {@code closed}, or {@code failed} when the provider refused it. */
  public String getStatus() {
    return status;
  }

  /** {@code single_use} (one payment of a fixed amount, then it closes) or {@code multiple_use}. */
  public String getUsage() {
    return usage;
  }

  /** The fixed amount in minor units; null when the customer types the amount. */
  public Long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  /** Shown on the code or in the customer's app where the provider supports it. */
  public String getName() {
    return name;
  }

  public String getDescription() {
    return description;
  }

  /** Your reference, unique in the account and mode. Payments of the code start their {@code order_id} with it. */
  public String getReference() {
    return reference;
  }

  public String getCustomerId() {
    return customerId;
  }

  public String getConnectionId() {
    return connectionId;
  }

  /** The adapter of the connection, e.g. {@code razorpay}. */
  public String getProvider() {
    return provider;
  }

  /** The provider's image of the code, when it hosts one. */
  public String getImageUrl() {
    return imageUrl;
  }

  /** The text the code encodes ({@code upi://pay?...}), when the provider gives it. */
  public String getUpiUri() {
    return upiUri;
  }

  /** An SVG image of the code drawn by PayMesh from {@code upi_uri}. Null in lists: retrieve the code for it. */
  public String getSvg() {
    return svg;
  }

  /** When PayMesh closes the code; null for never. */
  public String getExpiresAt() {
    return expiresAt;
  }

  /** Why a closed code closed: {@code paid}, {@code closed} or {@code expired}. */
  public String getCloseReason() {
    return closeReason;
  }

  public String getClosedAt() {
    return closedAt;
  }

  /** Why a failed code was not made. */
  public String getFailureMessage() {
    return failureMessage;
  }

  /** Payments received with the code. */
  public int getPaymentsCount() {
    return paymentsCount;
  }

  /** Their sum in minor units, before refunds. */
  public long getAmountReceived() {
    return amountReceived;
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

  public String getUpdatedAt() {
    return updatedAt;
  }
}

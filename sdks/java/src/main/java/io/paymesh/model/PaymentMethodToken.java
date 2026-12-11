package io.paymesh.model;

import com.fasterxml.jackson.databind.JsonNode;

/** A saved payment method token ({@code pmt_...}, spec 04 §4.6). */
public class PaymentMethodToken extends ApiResource {
  private String id;
  private String object;
  private String type;
  private JsonNode card;
  private String connectionId;
  private String providerTokenKind;
  private boolean portable;
  private String customerId;
  private String status;
  private boolean livemode;
  private String createdAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getType() {
    return type;
  }

  /** Card details: brand, last4, exp_month, exp_year, issuer_country. */
  public JsonNode getCard() {
    return card;
  }

  public String getConnectionId() {
    return connectionId;
  }

  public String getProviderTokenKind() {
    return providerTokenKind;
  }

  /** False: usable only on its provider connection. */
  public boolean isPortable() {
    return portable;
  }

  public String getCustomerId() {
    return customerId;
  }

  /**
   * {@code active}, or {@code detached} (only in the {@code payment_method.detached} event: the
   * method can no longer be used). New values may appear in later API versions.
   */
  public String getStatus() {
    return status;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }
}

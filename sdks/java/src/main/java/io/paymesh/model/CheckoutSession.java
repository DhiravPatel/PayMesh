package io.paymesh.model;

import com.fasterxml.jackson.databind.JsonNode;
import java.util.List;

/** A checkout session (spec 04 §4.4). Send {@code clientSecret} to checkout.js. */
public class CheckoutSession extends ApiResource {
  private String id;
  private String object;
  private CheckoutSessionStatus status;
  private long amount;
  private String currency;
  private String orderId;
  private List<String> allowedMethods;
  private List<String> methodOrder;
  private String url;
  private String clientSecret;
  private String paymentId;
  private String paymentLinkId;
  private String paymentPageId;
  private String returnUrl;
  private JsonNode ui;
  private String expiresAt;
  private String createdAt;
  private boolean livemode;
  private List<TransferPlanItem> transfers;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public CheckoutSessionStatus getStatus() {
    return status;
  }

  public long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  public String getOrderId() {
    return orderId;
  }

  public List<String> getAllowedMethods() {
    return allowedMethods;
  }

  public List<String> getMethodOrder() {
    return methodOrder;
  }

  public String getUrl() {
    return url;
  }

  /** Only present in the create response. */
  public String getClientSecret() {
    return clientSecret;
  }

  public String getPaymentId() {
    return paymentId;
  }

  /** The payment link that opened the session, or null. */
  public String getPaymentLinkId() {
    return paymentLinkId;
  }

  /** The payment page that opened the session, or null. */
  public String getPaymentPageId() {
    return paymentPageId;
  }

  public String getReturnUrl() {
    return returnUrl;
  }

  public JsonNode getUi() {
    return ui;
  }

  public String getExpiresAt() {
    return expiresAt;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public boolean isLivemode() {
    return livemode;
  }

  /** The session's split plan, passed to its payment; null when it has none. */
  public List<TransferPlanItem> getTransfers() {
    return transfers;
  }
}

package io.paymesh.model;

/** A payment link (spec 04 §4.7). */
public class PaymentLink extends ApiResource {
  private String id;
  private String object;
  private String url;
  private Long amount;
  private String currency;
  private String description;
  private String status;
  private Boolean active;
  private String expiresAt;
  private Integer maxUses;
  private String emailedAt;
  private String createdAt;
  private boolean livemode;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getUrl() {
    return url;
  }

  public Long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  public String getDescription() {
    return description;
  }

  public String getStatus() {
    return status;
  }

  public Boolean getActive() {
    return active;
  }

  public String getExpiresAt() {
    return expiresAt;
  }

  public Integer getMaxUses() {
    return maxUses;
  }

  /** When the link was last e-mailed to the customer. */
  public String getEmailedAt() {
    return emailedAt;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public boolean isLivemode() {
    return livemode;
  }
}

package io.paymesh.model;

import java.util.Map;

/** What a subscription costs and how often it is billed. */
public class Plan extends ApiResource {
  private String id;
  private String object;
  private String name;
  private String description;
  private Long amount;
  private String currency;
  private String frequency;
  private Integer trialDays;
  private boolean active;
  private Map<String, String> metadata;
  private boolean livemode;
  private String createdAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getName() {
    return name;
  }

  public String getDescription() {
    return description;
  }

  public Long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  public String getFrequency() {
    return frequency;
  }

  public Integer getTrialDays() {
    return trialDays;
  }

  public boolean isActive() {
    return active;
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
}

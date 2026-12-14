package io.paymesh.model;

import java.util.List;
import java.util.Map;

/** A discount on the plan's price of subscriptions. Its terms never change. */
public class Coupon extends ApiResource {
  private String id;
  private String object;
  private String code;
  private String name;
  private Integer percentOff;
  private Long amountOff;
  private String currency;
  private String duration;
  private Integer durationPeriods;
  private Integer maxRedemptions;
  private String redeemBy;
  private Integer timesRedeemed;
  private boolean active;
  private List<String> appliesTo;
  private Map<String, String> metadata;
  private boolean livemode;
  private String createdAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /** What a customer types, in capitals; null when it has none. */
  public String getCode() {
    return code;
  }

  public String getName() {
    return name;
  }

  /** Basis points: 1000 is 10%. Null when the coupon takes off {@link #getAmountOff()}. */
  public Integer getPercentOff() {
    return percentOff;
  }

  /** In minor units of the currency; never more than the price. */
  public Long getAmountOff() {
    return amountOff;
  }

  public String getCurrency() {
    return currency;
  }

  /** {@code once}, {@code repeating} ({@link #getDurationPeriods()} payments) or {@code forever}. */
  public String getDuration() {
    return duration;
  }

  public Integer getDurationPeriods() {
    return durationPeriods;
  }

  public Integer getMaxRedemptions() {
    return maxRedemptions;
  }

  public String getRedeemBy() {
    return redeemBy;
  }

  public Integer getTimesRedeemed() {
    return timesRedeemed;
  }

  public boolean isActive() {
    return active;
  }

  /**
   * Where it can be used: {@code subscriptions} and/or {@code payment_pages}, whose customers type its code on pages that
   * accept discount codes ({@link PaymentPage#isAllowCoupons()}).
   */
  public List<String> getAppliesTo() {
    return appliesTo;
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

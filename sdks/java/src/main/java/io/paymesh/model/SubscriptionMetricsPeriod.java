package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonProperty;

/**
 * One day, week or month of subscription metrics. Amounts in minor units; contraction and churn
 * are negative, and {@code netNew} is the sum of the five movements.
 */
public final class SubscriptionMetricsPeriod {
  private String start;
  private String end;
  private Long mrrStart;
  private Long mrrEnd;
  @JsonProperty("new")
  private Long newMrr;
  private Long expansion;
  private Long reactivation;
  private Long contraction;
  private Long churn;
  private Long netNew;
  private Integer subscriptionsStart;
  private Integer subscriptionsEnd;
  private Integer newSubscriptions;
  private Integer churnedSubscriptions;
  private Double subscriptionChurnRate;
  private Double revenueChurnRate;

  public String getStart() {
    return start;
  }

  /** Exclusive. */
  public String getEnd() {
    return end;
  }

  public Long getMrrStart() {
    return mrrStart;
  }

  public Long getMrrEnd() {
    return mrrEnd;
  }

  /** MRR of subscriptions that started counting ({@code new} on the wire). */
  public Long getNew() {
    return newMrr;
  }

  public Long getExpansion() {
    return expansion;
  }

  public Long getReactivation() {
    return reactivation;
  }

  /** Negative. */
  public Long getContraction() {
    return contraction;
  }

  /** Negative. */
  public Long getChurn() {
    return churn;
  }

  public Long getNetNew() {
    return netNew;
  }

  public Integer getSubscriptionsStart() {
    return subscriptionsStart;
  }

  public Integer getSubscriptionsEnd() {
    return subscriptionsEnd;
  }

  /** Subscriptions that started counting, new or reactivated. */
  public Integer getNewSubscriptions() {
    return newSubscriptions;
  }

  public Integer getChurnedSubscriptions() {
    return churnedSubscriptions;
  }

  /** Churned subscriptions ÷ subscriptions at the start, as a fraction; null when the period started with none. */
  public Double getSubscriptionChurnRate() {
    return subscriptionChurnRate;
  }

  /** −(churn + contraction) ÷ MRR at the start, as a fraction; null when the period started with no MRR. */
  public Double getRevenueChurnRate() {
    return revenueChurnRate;
  }
}

package io.paymesh.model;

/** One value of a breakdown's dimension. Amounts in minor units. */
public final class AnalyticsBreakdownRow {
  private String key;
  private String label;
  private String provider;
  private Integer payments;
  private Integer succeeded;
  private Integer failed;
  private Double successRate;
  private Long grossVolume;
  private Long failedAmount;
  private Long averageOrderValue;
  private Double paymentShare;
  private Double volumeShare;

  /** The value of the dimension; empty when the payments have none. */
  public String getKey() {
    return key;
  }

  /** A name for the key where there is one (a connection's display name, a weekday); null otherwise. */
  public String getLabel() {
    return label;
  }

  /** The adapter of a connection row; null otherwise. */
  public String getProvider() {
    return provider;
  }

  public Integer getPayments() {
    return payments;
  }

  public Integer getSucceeded() {
    return succeeded;
  }

  public Integer getFailed() {
    return failed;
  }

  public Double getSuccessRate() {
    return successRate;
  }

  public Long getGrossVolume() {
    return grossVolume;
  }

  /** Amount of the failed payments. */
  public Long getFailedAmount() {
    return failedAmount;
  }

  public Long getAverageOrderValue() {
    return averageOrderValue;
  }

  /** Share of all payments (of the failed payments for failure dimensions). */
  public Double getPaymentShare() {
    return paymentShare;
  }

  /** Share of the gross volume. */
  public Double getVolumeShare() {
    return volumeShare;
  }
}

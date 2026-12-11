package io.paymesh.model;

/** One step of a conversion funnel. */
public final class AnalyticsFunnelStep {
  private String step;
  private Integer count;
  private Double rate;

  public String getStep() {
    return step;
  }

  public Integer getCount() {
    return count;
  }

  /** The count over the first step's. */
  public Double getRate() {
    return rate;
  }
}

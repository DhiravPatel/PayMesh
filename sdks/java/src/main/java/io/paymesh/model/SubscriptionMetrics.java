package io.paymesh.model;

import java.util.List;

/**
 * Monthly recurring revenue now and its movements per period, in one currency, with periods in the
 * account's time zone. Amounts in minor units.
 */
public class SubscriptionMetrics extends ApiResource {
  private String object;
  private String currency;
  private String timezone;
  private String interval;
  private String from;
  private String to;
  private Current current;
  private List<SubscriptionMetricsPeriod> periods;

  public String getObject() {
    return object;
  }

  public String getCurrency() {
    return currency;
  }

  /** The account's time zone; periods start at its midnight. */
  public String getTimezone() {
    return timezone;
  }

  /** {@code day}, {@code week} or {@code month}. */
  public String getInterval() {
    return interval;
  }

  /** Start of the first period. */
  public String getFrom() {
    return from;
  }

  /** End of the last period. */
  public String getTo() {
    return to;
  }

  public Current getCurrent() {
    return current;
  }

  public List<SubscriptionMetricsPeriod> getPeriods() {
    return periods;
  }

  /** The state at the moment of the request. */
  public static final class Current {
    private Long mrr;
    private Long arr;
    private Integer subscriptions;
    private Integer customers;
    private Long arpu;

    public Long getMrr() {
      return mrr;
    }

    /** MRR × 12. */
    public Long getArr() {
      return arr;
    }

    /** Subscriptions that count in MRR. */
    public Integer getSubscriptions() {
      return subscriptions;
    }

    public Integer getCustomers() {
      return customers;
    }

    /** MRR per customer, rounded down. */
    public Long getArpu() {
      return arpu;
    }
  }
}

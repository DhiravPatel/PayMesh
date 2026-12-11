package io.paymesh.model;

import java.util.List;

/**
 * Revenue of a range in one currency ({@code GET /v1/admin/analytics/revenue}), compared with the
 * period of the same length before it, and per day, week or month in the account's time zone.
 * Computed from the payment records directly. Amounts in minor units.
 */
public class AnalyticsRevenue extends ApiResource {
  private String object;
  private String currency;
  private String timezone;
  private String interval;
  private String from;
  private String to;
  private Kpis current;
  private Kpis previous;
  private Change change;
  private List<Period> periods;
  private String label;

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

  public String getFrom() {
    return from;
  }

  public String getTo() {
    return to;
  }

  public Kpis getCurrent() {
    return current;
  }

  /** The period of the same length before {@code from}. */
  public Kpis getPrevious() {
    return previous;
  }

  public Change getChange() {
    return change;
  }

  public List<Period> getPeriods() {
    return periods;
  }

  /** What the figures are (PayMesh records, not bank settlement). */
  public String getLabel() {
    return label;
  }

  /** The totals of a period. Amounts in minor units; rates are fractions. */
  public static final class Kpis {
    private Integer payments;
    private Integer succeeded;
    private Integer failed;
    private Double successRate;
    private Long grossVolume;
    private Long averageOrderValue;
    private Integer refunds;
    private Long refundedAmount;
    private Double refundRate;
    private Integer disputes;
    private Long disputedAmount;
    private Long disputesLostAmount;
    private Double disputeRate;
    private Long netVolume;
    private Long feesReported;
    private Long estimatedFees;
    private Integer customers;

    /** Payments created in the period. */
    public Integer getPayments() {
      return payments;
    }

    public Integer getSucceeded() {
      return succeeded;
    }

    public Integer getFailed() {
      return failed;
    }

    /** Succeeded ÷ payments that reached a provider and ended. */
    public Double getSuccessRate() {
      return successRate;
    }

    /** Captured amount of the succeeded payments. */
    public Long getGrossVolume() {
      return grossVolume;
    }

    /** Gross volume ÷ succeeded, rounded down. */
    public Long getAverageOrderValue() {
      return averageOrderValue;
    }

    /** Refunds made in the period that succeeded. */
    public Integer getRefunds() {
      return refunds;
    }

    public Long getRefundedAmount() {
      return refundedAmount;
    }

    /** Refunded amount ÷ gross volume. */
    public Double getRefundRate() {
      return refundRate;
    }

    /** Disputes opened in the period. */
    public Integer getDisputes() {
      return disputes;
    }

    public Long getDisputedAmount() {
      return disputedAmount;
    }

    /** Amount of the period's disputes that were lost or accepted. */
    public Long getDisputesLostAmount() {
      return disputesLostAmount;
    }

    /** Disputes ÷ succeeded. */
    public Double getDisputeRate() {
      return disputeRate;
    }

    /** Gross volume − refunded amount − disputes lost amount. */
    public Long getNetVolume() {
      return netVolume;
    }

    /** Fees and taxes providers reported on the period's successes. */
    public Long getFeesReported() {
      return feesReported;
    }

    /** From the connections' fee schedules, by whole days. */
    public Long getEstimatedFees() {
      return estimatedFees;
    }

    /** Distinct customers with a succeeded payment. */
    public Integer getCustomers() {
      return customers;
    }
  }

  /** A period compared with the one before: changes of amounts and counts are fractions (0.12 is 12 % more), changes of rates are differences. */
  public static final class Change {
    private Double grossVolume;
    private Double netVolume;
    private Double succeeded;
    private Double averageOrderValue;
    private Double customers;
    private Double successRate;
    private Double refundRate;
    private Double disputeRate;

    /** Fraction; null when the period before had none. */
    public Double getGrossVolume() {
      return grossVolume;
    }

    /** Fraction; null when the period before had none. */
    public Double getNetVolume() {
      return netVolume;
    }

    /** Fraction; null when the period before had none. */
    public Double getSucceeded() {
      return succeeded;
    }

    /** Fraction; null when the period before had none. */
    public Double getAverageOrderValue() {
      return averageOrderValue;
    }

    /** Fraction; null when the period before had none. */
    public Double getCustomers() {
      return customers;
    }

    /** Difference of the rates. */
    public Double getSuccessRate() {
      return successRate;
    }

    /** Difference of the rates. */
    public Double getRefundRate() {
      return refundRate;
    }

    /** Difference of the rates. */
    public Double getDisputeRate() {
      return disputeRate;
    }
  }

  /** One day, week or month of the series. */
  public static final class Period {
    private String start;
    private String end;
    private Integer payments;
    private Integer succeeded;
    private Double successRate;
    private Long grossVolume;
    private Long refundedAmount;
    private Long disputesLostAmount;
    private Long netVolume;
    private Long averageOrderValue;

    public String getStart() {
      return start;
    }

    /** Exclusive. */
    public String getEnd() {
      return end;
    }

    public Integer getPayments() {
      return payments;
    }

    public Integer getSucceeded() {
      return succeeded;
    }

    public Double getSuccessRate() {
      return successRate;
    }

    public Long getGrossVolume() {
      return grossVolume;
    }

    public Long getRefundedAmount() {
      return refundedAmount;
    }

    public Long getDisputesLostAmount() {
      return disputesLostAmount;
    }

    public Long getNetVolume() {
      return netVolume;
    }

    public Long getAverageOrderValue() {
      return averageOrderValue;
    }
  }
}

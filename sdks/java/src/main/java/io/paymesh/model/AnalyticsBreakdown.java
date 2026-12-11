package io.paymesh.model;

import java.util.List;

/**
 * Payments of a range in one currency split by a dimension ({@code GET
 * /v1/admin/analytics/breakdown}).
 */
public class AnalyticsBreakdown extends ApiResource {
  private String object;
  private AnalyticsBreakdownDimension dimension;
  private String currency;
  private String timezone;
  private String from;
  private String to;
  private List<AnalyticsBreakdownRow> rows;
  private AnalyticsBreakdownRow other;
  private String label;

  public String getObject() {
    return object;
  }

  public AnalyticsBreakdownDimension getDimension() {
    return dimension;
  }

  public String getCurrency() {
    return currency;
  }

  public String getTimezone() {
    return timezone;
  }

  public String getFrom() {
    return from;
  }

  public String getTo() {
    return to;
  }

  public List<AnalyticsBreakdownRow> getRows() {
    return rows;
  }

  /** The rows past the limit summed; null when there are none. */
  public AnalyticsBreakdownRow getOther() {
    return other;
  }

  public String getLabel() {
    return label;
  }
}

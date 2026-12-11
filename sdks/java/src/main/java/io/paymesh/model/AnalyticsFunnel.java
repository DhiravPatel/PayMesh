package io.paymesh.model;

import java.util.List;

/**
 * Where payments are lost in a range ({@code GET /v1/admin/analytics/funnel}). Counts of every
 * currency.
 */
public class AnalyticsFunnel extends ApiResource {
  private String object;
  private String from;
  private String to;
  private List<AnalyticsFunnelStep> checkout;
  private Integer checkoutClosed;
  private List<AnalyticsFunnelStep> payments;
  private Integer failed;
  private Integer abandoned;
  private Integer pending;
  private Integer recoveredByRetry;
  private List<AnalyticsFunnelStep> paymentLinks;
  private String label;

  public String getObject() {
    return object;
  }

  public String getFrom() {
    return from;
  }

  public String getTo() {
    return to;
  }

  /** Checkout sessions: created, payment_started, completed. */
  public List<AnalyticsFunnelStep> getCheckout() {
    return checkout;
  }

  /** Sessions that expired or were cancelled without a payment. */
  public Integer getCheckoutClosed() {
    return checkoutClosed;
  }

  /** Payments: created, reached_provider, succeeded. */
  public List<AnalyticsFunnelStep> getPayments() {
    return payments;
  }

  /** Payments that reached a provider and failed. */
  public Integer getFailed() {
    return failed;
  }

  /** Expired or cancelled. */
  public Integer getAbandoned() {
    return abandoned;
  }

  /** Not ended yet. */
  public Integer getPending() {
    return pending;
  }

  /** Succeeded payments that needed more than one attempt (failover or reattempt). */
  public Integer getRecoveredByRetry() {
    return recoveredByRetry;
  }

  /** Payment links created in the range: created, paid, completed. */
  public List<AnalyticsFunnelStep> getPaymentLinks() {
    return paymentLinks;
  }

  public String getLabel() {
    return label;
  }
}

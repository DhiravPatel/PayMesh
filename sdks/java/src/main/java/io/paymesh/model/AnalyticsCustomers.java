package io.paymesh.model;

import java.util.List;

/**
 * Who paid in a range, in one currency ({@code GET /v1/admin/analytics/customers}). Paying customers
 * had a succeeded payment in the range: new ones had their first then, returning ones had paid
 * before; repeat customers paid more than once in it. Amounts in minor units.
 */
public class AnalyticsCustomers extends ApiResource {
  private String object;
  private String currency;
  private String timezone;
  private String from;
  private String to;
  private Integer payingCustomers;
  private Integer newCustomers;
  private Integer returningCustomers;
  private Integer repeatCustomers;
  private Double repeatRate;
  private Integer customersCreated;
  private Long revenuePerCustomer;
  private Double paymentsPerCustomer;
  private Long averageLifetimeValue;
  private Integer guestPayments;
  private Long guestVolume;
  private Long customerVolume;
  private List<TopCustomer> topCustomers;
  private String label;

  public String getObject() {
    return object;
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

  public Integer getPayingCustomers() {
    return payingCustomers;
  }

  public Integer getNewCustomers() {
    return newCustomers;
  }

  public Integer getReturningCustomers() {
    return returningCustomers;
  }

  public Integer getRepeatCustomers() {
    return repeatCustomers;
  }

  /** Repeat ÷ paying customers. */
  public Double getRepeatRate() {
    return repeatRate;
  }

  /** Customer records created in the range. */
  public Integer getCustomersCreated() {
    return customersCreated;
  }

  /** Per paying customer, rounded down. */
  public Long getRevenuePerCustomer() {
    return revenuePerCustomer;
  }

  public Double getPaymentsPerCustomer() {
    return paymentsPerCustomer;
  }

  /** Per paying customer, rounded down. */
  public Long getAverageLifetimeValue() {
    return averageLifetimeValue;
  }

  /** Succeeded payments without a customer. */
  public Integer getGuestPayments() {
    return guestPayments;
  }

  public Long getGuestVolume() {
    return guestVolume;
  }

  public Long getCustomerVolume() {
    return customerVolume;
  }

  public List<TopCustomer> getTopCustomers() {
    return topCustomers;
  }

  public String getLabel() {
    return label;
  }

  /** A customer by what they paid in the range. */
  public static final class TopCustomer {
    private String customerId;
    private String reference;
    private Integer payments;
    private Long grossVolume;
    private Long lifetimeValue;
    private String firstPaidAt;
    private String lastPaidAt;

    public String getCustomerId() {
      return customerId;
    }

    /** Null when the customer has none. */
    public String getReference() {
      return reference;
    }

    public Integer getPayments() {
      return payments;
    }

    public Long getGrossVolume() {
      return grossVolume;
    }

    /** All their succeeded payments to date in the currency. */
    public Long getLifetimeValue() {
      return lifetimeValue;
    }

    public String getFirstPaidAt() {
      return firstPaidAt;
    }

    public String getLastPaidAt() {
      return lastPaidAt;
    }
  }
}

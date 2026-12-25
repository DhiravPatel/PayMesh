package io.paymesh.model;

import java.util.List;

/** What one customer ordered on a payment page. */
public class PaymentPageOrder extends ApiResource {
  private String id;
  private String object;
  private String paymentPageId;
  private String checkoutSessionId;
  private String paymentId;
  private String status;
  private long amount;
  private String currency;
  private List<Line> lines;
  private Discount discount;
  private Customer customer;
  private List<Answer> answers;
  private String paidAt;
  private boolean livemode;
  private String createdAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getPaymentPageId() {
    return paymentPageId;
  }

  public String getCheckoutSessionId() {
    return checkoutSessionId;
  }

  /** The payment that paid it; null while open. */
  public String getPaymentId() {
    return paymentId;
  }

  /** {@code paid}, or {@code open}: the customer may still be paying, or may have left without paying. */
  public String getStatus() {
    return status;
  }

  /** After {@link #getDiscount()}. */
  public long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  public List<Line> getLines() {
    return lines;
  }

  /** What a discount code took off; null when the customer used none. */
  public Discount getDiscount() {
    return discount;
  }

  /** Masked without {@code expand("customer_pii")}; null in events. */
  public Customer getCustomer() {
    return customer;
  }

  /** Null without {@code expand("customer_pii")}. */
  public List<Answer> getAnswers() {
    return answers;
  }

  public String getPaidAt() {
    return paidAt;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  /** What was ordered of one item, as it was then. */
  public static final class Line {
    private String itemId;
    private String name;
    private long unitAmount;
    private int quantity;
    private long amount;
    private int restocked;

    public String getItemId() {
      return itemId;
    }

    public String getName() {
      return name;
    }

    public long getUnitAmount() {
      return unitAmount;
    }

    public int getQuantity() {
      return quantity;
    }

    public long getAmount() {
      return amount;
    }

    /** How many of {@link #getQuantity()} were put back into the item's stock. */
    public int getRestocked() {
      return restocked;
    }
  }

  /** What a discount code took off an order. The order's amount is after it. */
  public static final class Discount {
    private String couponId;
    private String code;
    private long amount;

    public String getCouponId() {
      return couponId;
    }

    /** The code the customer typed, in capitals. */
    public String getCode() {
      return code;
    }

    public long getAmount() {
      return amount;
    }
  }

  /** Who ordered. */
  public static final class Customer {
    private String name;
    private String email;
    private String phone;

    public String getName() {
      return name;
    }

    public String getEmail() {
      return email;
    }

    public String getPhone() {
      return phone;
    }
  }

  /** A customer's answer to one of your questions. */
  public static final class Answer {
    private String key;
    private String label;
    private String value;

    public String getKey() {
      return key;
    }

    public String getLabel() {
      return label;
    }

    public String getValue() {
      return value;
    }
  }
}

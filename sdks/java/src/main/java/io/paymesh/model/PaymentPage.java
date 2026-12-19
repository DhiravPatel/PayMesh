package io.paymesh.model;

import java.util.List;
import java.util.Map;

/**
 * A public page with one or more things to pay for; share its {@link #getUrl()}. Each order on it is
 * kept as a {@link PaymentPageOrder}.
 */
public class PaymentPage extends ApiResource {
  private String id;
  private String object;
  private String url;
  private String slug;
  private String status;
  private String title;
  private String description;
  private String currency;
  private List<Item> items;
  private CustomerFields customerFields;
  private List<Field> fields;
  private String buttonText;
  private String successMessage;
  private String themeColor;
  private boolean allowCoupons;
  private List<String> allowedMethods;
  private String returnUrl;
  private Map<String, String> metadata;
  private String expiresAt;
  private long ordersPaid;
  private long amountPaid;
  private List<TransferPlanItem> transfers;
  private String qrCode;
  private boolean livemode;
  private String createdAt;
  private String updatedAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /** The public address to share. */
  public String getUrl() {
    return url;
  }

  public String getSlug() {
    return slug;
  }

  /** {@code active}, {@code inactive} or {@code expired}. */
  public String getStatus() {
    return status;
  }

  public String getTitle() {
    return title;
  }

  public String getDescription() {
    return description;
  }

  public String getCurrency() {
    return currency;
  }

  public List<Item> getItems() {
    return items;
  }

  /** Which contact details the page asks for. */
  public CustomerFields getCustomerFields() {
    return customerFields;
  }

  /** Your own questions. */
  public List<Field> getFields() {
    return fields;
  }

  /** Null for the default text. */
  public String getButtonText() {
    return buttonText;
  }

  /** Shown after the payment. */
  public String getSuccessMessage() {
    return successMessage;
  }

  /** {@code #RRGGBB}; null for the default colour. */
  public String getThemeColor() {
    return themeColor;
  }

  /**
   * The page asks for a discount code: one of the account's coupons whose {@link Coupon#getAppliesTo()} lists
   * {@code payment_pages}.
   */
  public boolean isAllowCoupons() {
    return allowCoupons;
  }

  /** Null when every method is allowed. */
  public List<String> getAllowedMethods() {
    return allowedMethods;
  }

  public String getReturnUrl() {
    return returnUrl;
  }

  public Map<String, String> getMetadata() {
    return metadata;
  }

  /** Null when the page never expires. */
  public String getExpiresAt() {
    return expiresAt;
  }

  public long getOrdersPaid() {
    return ordersPaid;
  }

  /** What paid orders add up to, refunds not deducted. */
  public long getAmountPaid() {
    return amountPaid;
  }

  /** Splits every order's payment; null without a plan. */
  public List<TransferPlanItem> getTransfers() {
    return transfers;
  }

  /** A QR code of the URL as an SVG image; only with {@code expand("qr_code")} on one page. */
  public String getQrCode() {
    return qrCode;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public String getUpdatedAt() {
    return updatedAt;
  }

  /** Something to pay for. */
  public static final class Item {
    private String id;
    private String name;
    private String description;
    private PaymentLinkAmountType amountType;
    private long amount;
    private Long minAmount;
    private Long maxAmount;
    private boolean required;
    private int maxQuantity;
    private Long stock;
    private long sold;
    private List<TransferPlanItem> transfers;

    public String getId() {
      return id;
    }

    public String getName() {
      return name;
    }

    public String getDescription() {
      return description;
    }

    /** {@link PaymentLinkAmountType#CUSTOMER_CHOICE} when the customer types the amount ({@code amount} is then the suggestion). */
    public PaymentLinkAmountType getAmountType() {
      return amountType;
    }

    public long getAmount() {
      return amount;
    }

    /** Customer-choice items: the least the customer may pay; null when there is no lower bound. */
    public Long getMinAmount() {
      return minAmount;
    }

    /** Customer-choice items: the most the customer may pay; null when there is no upper bound. */
    public Long getMaxAmount() {
      return maxAmount;
    }

    /** Every order has at least one. */
    public boolean isRequired() {
      return required;
    }

    /** How many one order may have. */
    public int getMaxQuantity() {
      return maxQuantity;
    }

    /** How many can be sold in all; null for no limit. */
    public Long getStock() {
      return stock;
    }

    public long getSold() {
      return sold;
    }

    /** The item's own split plan; null without one, where the page's applies. */
    public List<TransferPlanItem> getTransfers() {
      return transfers;
    }
  }

  /** Each is {@code required}, {@code optional} or {@code off}. */
  public static final class CustomerFields {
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

  /** One of your own questions. */
  public static final class Field {
    private String key;
    private String label;
    private String type;
    private boolean required;
    private List<String> options;

    public String getKey() {
      return key;
    }

    /** The question shown to the customer. */
    public String getLabel() {
      return label;
    }

    /** {@code text}, {@code textarea}, {@code number}, {@code date}, {@code select} or {@code checkbox}. */
    public String getType() {
      return type;
    }

    public boolean isRequired() {
      return required;
    }

    /** The choices of a {@code select}. */
    public List<String> getOptions() {
      return options;
    }
  }
}

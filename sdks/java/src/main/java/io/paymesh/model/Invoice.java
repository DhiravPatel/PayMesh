package io.paymesh.model;

import java.util.List;

/**
 * A tax invoice of a payment, or a credit note against one ({@code kind}). Prices include tax. An
 * issued document never changes; refunds get credit notes automatically. A draft waits for what
 * {@code draft_reason} names; the customer can complete it at {@code url}. The buyer is masked
 * unless expanded with {@code customer_pii}.
 */
public class Invoice extends ApiResource {
  private String id;
  private String object;
  private String kind;
  private String status;
  private String draftReason;
  private String number;
  private String title;
  private String issuedAt;
  private String issueDate;
  private String paymentId;
  private String orderId;
  private String customerId;
  private String invoiceId;
  private String refundId;
  private String currency;
  private Long amount;
  private Long taxableAmount;
  private Long taxAmount;
  private Long amountCredited;
  private List<Line> lines;
  private List<Tax> taxes;
  private Party seller;
  private Party buyer;
  private Place placeOfSupply;
  private String reason;
  private String note;
  private String url;
  private boolean livemode;
  private String createdAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /** {@code invoice} or {@code credit_note}. */
  public String getKind() {
    return kind;
  }

  /** {@code draft} or {@code issued}. */
  public String getStatus() {
    return status;
  }

  /** {@code buyer_state_unknown}, {@code buyer_details_required} or {@code buyer_tax_id_invalid}. */
  public String getDraftReason() {
    return draftReason;
  }

  /** Consecutive per financial year, e.g. INV-2627-00001. */
  public String getNumber() {
    return number;
  }

  public String getTitle() {
    return title;
  }

  public String getIssuedAt() {
    return issuedAt;
  }

  public String getIssueDate() {
    return issueDate;
  }

  public String getPaymentId() {
    return paymentId;
  }

  public String getOrderId() {
    return orderId;
  }

  public String getCustomerId() {
    return customerId;
  }

  /** Credit notes: the invoice credited. */
  public String getInvoiceId() {
    return invoiceId;
  }

  public String getRefundId() {
    return refundId;
  }

  public String getCurrency() {
    return currency;
  }

  public Long getAmount() {
    return amount;
  }

  public Long getTaxableAmount() {
    return taxableAmount;
  }

  public Long getTaxAmount() {
    return taxAmount;
  }

  public Long getAmountCredited() {
    return amountCredited;
  }

  public List<Line> getLines() {
    return lines;
  }

  public List<Tax> getTaxes() {
    return taxes;
  }

  public Party getSeller() {
    return seller;
  }

  public Party getBuyer() {
    return buyer;
  }

  public Place getPlaceOfSupply() {
    return placeOfSupply;
  }

  public String getReason() {
    return reason;
  }

  public String getNote() {
    return note;
  }

  /** The page of the document. */
  public String getUrl() {
    return url;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  /** One item. The amount includes its tax; the rate is in basis points. */
  public static final class Line {
    private String description;
    private String code;
    private Long quantity;
    private String unit;
    private Long amount;
    private Integer taxRate;
    private Long taxableAmount;
    private Long taxAmount;

    public String getDescription() {
      return description;
    }

    public String getCode() {
      return code;
    }

    public Long getQuantity() {
      return quantity;
    }

    public String getUnit() {
      return unit;
    }

    public Long getAmount() {
      return amount;
    }

    public Integer getTaxRate() {
      return taxRate;
    }

    public Long getTaxableAmount() {
      return taxableAmount;
    }

    public Long getTaxAmount() {
      return taxAmount;
    }
  }

  /** One tax, e.g. CGST at rate "9" (percent). */
  public static final class Tax {
    private String name;
    private String rate;
    private Long amount;

    public String getName() {
      return name;
    }

    public String getRate() {
      return rate;
    }

    public Long getAmount() {
      return amount;
    }
  }

  /** The seller or the buyer. */
  public static final class Party {
    private String name;
    private String taxId;
    private Address address;

    public String getName() {
      return name;
    }

    public String getTaxId() {
      return taxId;
    }

    public Address getAddress() {
      return address;
    }
  }

  /** An Indian GST state ("96": other countries). */
  public static final class Place {
    private String code;
    private String name;

    public String getCode() {
      return code;
    }

    public String getName() {
      return name;
    }
  }
}

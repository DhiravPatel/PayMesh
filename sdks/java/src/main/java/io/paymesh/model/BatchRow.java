package io.paymesh.model;

/** One row of a batch, with what it made or why it was not made. */
public class BatchRow extends ApiResource {
  private String id;
  private String object;
  private int rowNumber;
  private String status;
  private String objectId;
  private String url;
  private RowError error;
  private Long amount;
  private String currency;
  private String reference;
  private String paymentId;
  private String orderId;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /** The row's place in the request, from 1. */
  public int getRowNumber() {
    return rowNumber;
  }

  /** {@code pending}, {@code created}, {@code failed} or {@code skipped}. */
  public String getStatus() {
    return status;
  }

  /** The payment link or refund made. */
  public String getObjectId() {
    return objectId;
  }

  /** The payment link's URL. */
  public String getUrl() {
    return url;
  }

  /** Why the row was not made; null otherwise. */
  public RowError getError() {
    return error;
  }

  public Long getAmount() {
    return amount;
  }

  public String getCurrency() {
    return currency;
  }

  /** The link's {@code reference} or the refund's {@code refund_reference}. */
  public String getReference() {
    return reference;
  }

  public String getPaymentId() {
    return paymentId;
  }

  public String getOrderId() {
    return orderId;
  }

  /** Why a row was not made. */
  public static final class RowError {
    private String code;
    private String param;
    private String message;

    public String getCode() {
      return code;
    }

    public String getParam() {
      return param;
    }

    public String getMessage() {
      return message;
    }
  }
}

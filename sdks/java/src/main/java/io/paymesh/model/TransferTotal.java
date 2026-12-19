package io.paymesh.model;

/** What moved in a period, for one recipient and currency, or (by currency) for all recipients. Amounts are in minor units. */
public class TransferTotal extends ApiResource {
  private String id;
  private String object;
  private String recipientId;
  private String recipientName;
  private String recipientReference;
  private String currency;
  private long transferred;
  private long transferCount;
  private long reversed;
  private long reversalCount;
  private long net;
  private boolean livemode;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /** Null with {@code group_by=currency}. */
  public String getRecipientId() {
    return recipientId;
  }

  public String getRecipientName() {
    return recipientName;
  }

  public String getRecipientReference() {
    return recipientReference;
  }

  public String getCurrency() {
    return currency;
  }

  public long getTransferred() {
    return transferred;
  }

  public long getTransferCount() {
    return transferCount;
  }

  public long getReversed() {
    return reversed;
  }

  public long getReversalCount() {
    return reversalCount;
  }

  /** Transferred less reversed; may be negative. */
  public long getNet() {
    return net;
  }

  public boolean isLivemode() {
    return livemode;
  }
}

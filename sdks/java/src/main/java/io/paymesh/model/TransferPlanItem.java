package io.paymesh.model;

/**
 * One transfer of a split plan, made once the payment is captured; used both in requests ({@code transfers} of a payment,
 * checkout session, payment link, payment page, subscription or mandate execution) and responses. Give either an amount or a percent:
 *
 * <pre>{@code TransferPlanItem.ofPercent("trcp_...", 87.5)  TransferPlanItem.ofAmount("trcp_...", 2000).hold(7)}</pre>
 */
public final class TransferPlanItem {
  private String recipientId;
  private Long amount;
  private Double percent;
  private Boolean onHold;
  private Integer holdDays;
  private String description;

  public TransferPlanItem() {}

  private TransferPlanItem(String recipientId) {
    this.recipientId = recipientId;
  }

  /** A fixed amount, in minor units. */
  public static TransferPlanItem ofAmount(String recipientId, long amount) {
    TransferPlanItem item = new TransferPlanItem(recipientId);
    item.amount = amount;
    return item;
  }

  /**
   * A percentage of the captured amount (0.01 to 100, at most two decimals), rounded down to the minor unit; sent as a JSON
   * number. The only choice for payments whose amount varies (links paid in parts or at the customer's choice).
   */
  public static TransferPlanItem ofPercent(String recipientId, double percent) {
    TransferPlanItem item = new TransferPlanItem(recipientId);
    item.percent = percent;
    return item;
  }

  /** Holds the transfer until it is released. */
  public TransferPlanItem hold() {
    this.onHold = Boolean.TRUE;
    return this;
  }

  /** Holds the transfer and releases it this many days after it is made (0 to 365; 0 holds it until released). */
  public TransferPlanItem hold(int holdDays) {
    this.onHold = Boolean.TRUE;
    this.holdDays = holdDays;
    return this;
  }

  /** Up to 255 characters, copied to the transfer. */
  public TransferPlanItem description(String description) {
    this.description = description;
    return this;
  }

  public String getRecipientId() {
    return recipientId;
  }

  /** Minor units; null when the item has a percent. */
  public Long getAmount() {
    return amount;
  }

  /** Of the captured amount; null when the item has an amount. */
  public Double getPercent() {
    return percent;
  }

  /** null when not held. */
  public Boolean getOnHold() {
    return onHold;
  }

  public boolean isOnHold() {
    return Boolean.TRUE.equals(onHold);
  }

  /** With on_hold, days after which the transfer is released; null (or 0) when it is held until released. */
  public Integer getHoldDays() {
    return holdDays;
  }

  public String getDescription() {
    return description;
  }
}

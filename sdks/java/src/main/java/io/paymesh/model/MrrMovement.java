package io.paymesh.model;

/** One change of a subscription's monthly recurring revenue. Amounts in minor units. */
public class MrrMovement extends ApiResource {
  private String id;
  private String object;
  private String subscriptionId;
  private String customerId;
  private String planId;
  private String currency;
  private MrrMovementKind kind;
  private Long mrrDelta;
  private Long mrrAfter;
  private Integer subscriberDelta;
  private String status;
  private String occurredAt;
  private boolean livemode;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getSubscriptionId() {
    return subscriptionId;
  }

  public String getCustomerId() {
    return customerId;
  }

  public String getPlanId() {
    return planId;
  }

  public String getCurrency() {
    return currency;
  }

  public MrrMovementKind getKind() {
    return kind;
  }

  /** The change, never 0: negative for contraction and churn. */
  public Long getMrrDelta() {
    return mrrDelta;
  }

  /** The subscription's MRR after the change. */
  public Long getMrrAfter() {
    return mrrAfter;
  }

  /** 1 when the subscription starts counting, -1 when it stops, else 0. */
  public Integer getSubscriberDelta() {
    return subscriberDelta;
  }

  /** The subscription's status after the change. */
  public String getStatus() {
    return status;
  }

  public String getOccurredAt() {
    return occurredAt;
  }

  public boolean isLivemode() {
    return livemode;
  }
}

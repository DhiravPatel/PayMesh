package io.paymesh.model;

/**
 * A message sent to a customer by SMS or WhatsApp ({@code msg_...}), as listed: the phone number is
 * masked and the text is not kept.
 */
public class CustomerMessage extends ApiResource {
  private String id;
  private String object;
  private String endpointId;
  private String channel;
  private String kind;
  private String objectType;
  private String objectId;
  private String to;
  private String status;
  private Integer attempts;
  private String lastError;
  private boolean livemode;
  private String createdAt;
  private String sentAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getEndpointId() {
    return endpointId;
  }

  /** {@code sms} or {@code whatsapp}. */
  public String getChannel() {
    return channel;
  }

  /** e.g. {@code payment_link}, {@code receipt}, {@code test}. */
  public String getKind() {
    return kind;
  }

  /** {@code payment_link}, {@code subscription}, {@code payment} or {@code message_endpoint}. */
  public String getObjectType() {
    return objectType;
  }

  public String getObjectId() {
    return objectId;
  }

  /** The phone number, masked. */
  public String getTo() {
    return to;
  }

  /** {@code queued}, {@code sent} or {@code failed}. */
  public String getStatus() {
    return status;
  }

  public Integer getAttempts() {
    return attempts;
  }

  public String getLastError() {
    return lastError;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public String getSentAt() {
    return sentAt;
  }
}

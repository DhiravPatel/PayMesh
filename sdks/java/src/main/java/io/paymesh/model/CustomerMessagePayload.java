package io.paymesh.model;

import java.util.Map;

/**
 * What a message endpoint receives: one message to send with the merchant's SMS or WhatsApp
 * provider. {@link #getText()} is ready to send as SMS; for WhatsApp use {@link #getTemplate()} (the
 * kind) and {@link #getVariables()} with an approved template. Deduplicate on {@link #getId()}.
 */
public class CustomerMessagePayload extends ApiResource {
  private String id;
  private String object;
  private String kind;
  private String channel;
  private String to;
  private String text;
  private String template;
  private Map<String, String> variables;
  private String objectType;
  private String objectId;
  private boolean livemode;
  private String createdAt;

  /** The {@code msg_...} id, also sent as {@code PayMesh-Event-Id}. */
  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getKind() {
    return kind;
  }

  /** {@code sms} or {@code whatsapp}. */
  public String getChannel() {
    return channel;
  }

  /** The customer's phone number in international format. */
  public String getTo() {
    return to;
  }

  /** Plain text, at most 640 characters. */
  public String getText() {
    return text;
  }

  public String getTemplate() {
    return template;
  }

  /** merchant, amount, url and, by kind, description, plan, date, price, order_id, expires_at. */
  public Map<String, String> getVariables() {
    return variables;
  }

  public String getObjectType() {
    return objectType;
  }

  public String getObjectId() {
    return objectId;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }
}

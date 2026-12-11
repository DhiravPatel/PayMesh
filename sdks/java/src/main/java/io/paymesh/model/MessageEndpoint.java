package io.paymesh.model;

import java.util.List;

/**
 * A message endpoint ({@code mep_...}): the merchant's https URL that receives each SMS or WhatsApp
 * message for customers and sends it with the merchant's own provider. Messages are signed like
 * webhooks with {@link #getSecret()} (verify them with {@code Webhook.constructCustomerMessage}).
 */
public class MessageEndpoint extends ApiResource {
  private String id;
  private String object;
  private String channel;
  private String target;
  private List<String> kinds;
  private String status;
  private String lastSentAt;
  private String lastError;
  private String lastErrorAt;
  private boolean livemode;
  private String createdAt;
  private String secret;
  private boolean deleted;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /** {@code sms} or {@code whatsapp}. */
  public String getChannel() {
    return channel;
  }

  /** The host of the URL; the URL itself is kept secret. */
  public String getTarget() {
    return target;
  }

  /** The message kinds sent to this endpoint, e.g. {@code payment_link}, {@code receipt}. */
  public List<String> getKinds() {
    return kinds;
  }

  /** {@code active} or {@code paused}. */
  public String getStatus() {
    return status;
  }

  public String getLastSentAt() {
    return lastSentAt;
  }

  public String getLastError() {
    return lastError;
  }

  public String getLastErrorAt() {
    return lastErrorAt;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  /** The {@code whsec_...} signing secret; only in the response that created the endpoint. */
  public String getSecret() {
    return secret;
  }

  /** True in the response of a delete. */
  public boolean isDeleted() {
    return deleted;
  }
}

package io.paymesh.model;

/** The result of sending a test message to a message endpoint. */
public class MessageEndpointTest extends ApiResource {
  private String object;
  private String messageId;
  private boolean delivered;
  private String error;

  public String getObject() {
    return object;
  }

  /** The {@code msg_...} id of the test message. */
  public String getMessageId() {
    return messageId;
  }

  /** Whether the endpoint accepted the message (answered 2xx). */
  public boolean isDelivered() {
    return delivered;
  }

  /** Why it was not delivered; empty when it was. */
  public String getError() {
    return error;
  }
}

package io.paymesh.model;

import java.util.Map;

/**
 * An account at the provider that payments can be transferred to, such as a Razorpay Route linked account ({@code acc_...}).
 * PayMesh keeps only the provider's id and your label.
 */
public class TransferRecipient extends ApiResource {
  private String id;
  private String object;
  private String connectionId;
  private String providerAccountId;
  private String name;
  private String reference;
  private String status;
  private Map<String, String> metadata;
  private boolean livemode;
  private String createdAt;
  private String updatedAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getConnectionId() {
    return connectionId;
  }

  /** The provider's id of the account, e.g. Razorpay's {@code acc_...}. */
  public String getProviderAccountId() {
    return providerAccountId;
  }

  public String getName() {
    return name;
  }

  /** Your reference; null when none was given. */
  public String getReference() {
    return reference;
  }

  /** {@code active}, or {@code disabled} (no new transfers). */
  public String getStatus() {
    return status;
  }

  public Map<String, String> getMetadata() {
    return metadata;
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
}

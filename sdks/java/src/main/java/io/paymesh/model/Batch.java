package io.paymesh.model;

/** Many payment links or refunds made in the background. */
public class Batch extends ApiResource {
  private String id;
  private String object;
  private String type;
  private String name;
  private String status;
  private String error;
  private int total;
  private int pending;
  private int created;
  private int failed;
  private int skipped;
  private String waitUntil;
  private String waitReason;
  private boolean livemode;
  private String createdAt;
  private String completedAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /** {@code payment_links} or {@code refunds}. */
  public String getType() {
    return type;
  }

  public String getName() {
    return name;
  }

  /** {@code pending}, {@code running}, {@code cancelled} or {@code completed} (every row was tried; some may have failed). */
  public String getStatus() {
    return status;
  }

  /** Why PayMesh stopped the batch, e.g. because its API key was revoked; null otherwise. */
  public String getError() {
    return error;
  }

  public int getTotal() {
    return total;
  }

  public int getPending() {
    return pending;
  }

  /** Rows whose payment link or refund exists. A refund may still fail at the provider. */
  public int getCreated() {
    return created;
  }

  public int getFailed() {
    return failed;
  }

  /** Rows not made because the batch was cancelled. */
  public int getSkipped() {
    return skipped;
  }

  /** When a batch that waits for a limit goes on; null when it does not wait. */
  public String getWaitUntil() {
    return waitUntil;
  }

  public String getWaitReason() {
    return waitReason;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public String getCompletedAt() {
    return completedAt;
  }
}

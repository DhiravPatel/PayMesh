package io.paymesh.model;

/** The response of a delete that returns no object. */
public class DeletedObject extends ApiResource {
  private String id;
  private String object;
  private boolean deleted;

  public String getId() {
    return id;
  }

  /** The kind of object deleted, e.g. {@code report_schedule}. */
  public String getObject() {
    return object;
  }

  public boolean isDeleted() {
    return deleted;
  }
}

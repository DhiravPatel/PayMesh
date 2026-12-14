package io.paymesh.model;

/**
 * An active member of the account who may receive a kind of report; put {@link #getId()} in a
 * report schedule's {@code recipients}.
 */
public class ReportRecipient extends ApiResource {
  private String id;
  private String object;
  private String name;
  private String email;
  private String role;

  /** The user id ({@code usr_...}). */
  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /** Null when the member has not set a name. */
  public String getName() {
    return name;
  }

  public String getEmail() {
    return email;
  }

  public String getRole() {
    return role;
  }
}

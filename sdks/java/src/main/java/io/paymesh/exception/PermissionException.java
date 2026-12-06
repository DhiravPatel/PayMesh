package io.paymesh.exception;

/** {@code permission_error} (403): missing scope or role. */
public class PermissionException extends PayMeshException {
  private static final long serialVersionUID = 1L;

  public PermissionException(String message, Builder b, Throwable cause) {
    super(message, b, cause);
  }
}

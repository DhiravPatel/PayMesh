package io.paymesh.exception;

/** {@code authentication_error} (401): bad, expired or revoked key. */
public class AuthenticationException extends PayMeshException {
  private static final long serialVersionUID = 1L;

  public AuthenticationException(String message, Builder b, Throwable cause) {
    super(message, b, cause);
  }
}

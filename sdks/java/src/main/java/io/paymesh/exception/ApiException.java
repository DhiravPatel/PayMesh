package io.paymesh.exception;

/** Generic API error: 5xx, {@code api_error}, {@code provider_error}, {@code payment_error} or unrecognised errors. */
public class ApiException extends PayMeshException {
  private static final long serialVersionUID = 1L;

  public ApiException(String message, Builder b, Throwable cause) {
    super(message, b, cause);
  }
}

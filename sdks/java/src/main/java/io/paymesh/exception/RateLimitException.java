package io.paymesh.exception;

/** {@code rate_limit_error} (429): retried automatically; thrown once retries are exhausted. */
public class RateLimitException extends PayMeshException {
  private static final long serialVersionUID = 1L;

  public RateLimitException(String message, Builder b, Throwable cause) {
    super(message, b, cause);
  }
}

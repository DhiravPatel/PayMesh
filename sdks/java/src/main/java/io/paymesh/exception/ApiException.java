package io.paymesh.exception;

/**
 * Generic API error: 5xx, {@code api_error}, {@code provider_error}, an invalid response or an
 * unrecognised error. 402 {@code payment_error} is raised as the subclass {@link PaymentException}.
 */
public class ApiException extends PayMeshException {
  private static final long serialVersionUID = 1L;

  public ApiException(String message, Builder b, Throwable cause) {
    super(message, b, cause);
  }
}

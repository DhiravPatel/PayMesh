package io.paymesh.exception;

/** {@code invalid_request_error} (400, 404, 409, 422): fix the request; never retried. */
public class InvalidRequestException extends PayMeshException {
  private static final long serialVersionUID = 1L;

  public InvalidRequestException(String message, Builder b, Throwable cause) {
    super(message, b, cause);
  }
}

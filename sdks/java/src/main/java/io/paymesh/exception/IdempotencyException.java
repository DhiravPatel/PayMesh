package io.paymesh.exception;

/** Idempotency errors: {@code idempotency_key_required}, {@code idempotency_key_reused}, {@code idempotency_request_in_progress}. */
public class IdempotencyException extends PayMeshException {
  private static final long serialVersionUID = 1L;

  public IdempotencyException(String message, Builder b, Throwable cause) {
    super(message, b, cause);
  }
}

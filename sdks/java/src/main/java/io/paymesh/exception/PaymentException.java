package io.paymesh.exception;

/**
 * {@code payment_error} (402): for example {@code risk_blocked}, or a decline when
 * {@code decline_as_error} is enabled. Never retried automatically. A subclass of
 * {@link ApiException}, so existing {@code catch (ApiException e)} blocks still see it.
 */
public class PaymentException extends ApiException {
  private static final long serialVersionUID = 1L;

  public PaymentException(String message, Builder b, Throwable cause) {
    super(message, b, cause);
  }
}

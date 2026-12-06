package io.paymesh.exception;

/** Webhook signature, timestamp or payload could not be verified. Respond with HTTP 400. */
public class SignatureVerificationException extends PayMeshException {
  private static final long serialVersionUID = 1L;

  public SignatureVerificationException(String message) {
    this(message, null);
  }

  public SignatureVerificationException(String message, Throwable cause) {
    super(message, new Builder().code("signature_verification_failed"), cause);
  }
}

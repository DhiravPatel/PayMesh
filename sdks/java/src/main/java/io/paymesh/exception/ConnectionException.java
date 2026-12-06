package io.paymesh.exception;

/** Network failure talking to PayMesh (no HTTP response was received). */
public class ConnectionException extends PayMeshException {
  private static final long serialVersionUID = 1L;

  public ConnectionException(String message, Builder b, Throwable cause) {
    super(message, b, cause);
  }
}

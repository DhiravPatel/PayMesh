package io.paymesh.exception;

import com.fasterxml.jackson.databind.JsonNode;

/**
 * Base class of every exception thrown by the SDK (unchecked). Exposes the fields of the PayMesh
 * error envelope (spec 04 §4.2).
 */
public class PayMeshException extends RuntimeException {
  private static final long serialVersionUID = 1L;

  private final String code;
  private final String param;
  private final String requestId;
  private final boolean retryable;
  private final int statusCode;
  private final String type;
  private final String docUrl;
  private final transient JsonNode provider;
  private final transient JsonNode details;

  public PayMeshException(String message, Builder b, Throwable cause) {
    super(message, cause);
    this.code = b.code;
    this.param = b.param;
    this.requestId = b.requestId;
    this.retryable = b.retryable;
    this.statusCode = b.statusCode;
    this.type = b.type;
    this.docUrl = b.docUrl;
    this.provider = b.provider;
    this.details = b.details;
  }

  /** PayMesh error code, e.g. {@code amount_invalid} (04 §4.12). */
  public String getCode() {
    return code;
  }

  /** Request parameter the error refers to, if any. */
  public String getParam() {
    return param;
  }

  /** PayMesh request ID from the error body or the {@code PayMesh-Request-Id} header. */
  public String getRequestId() {
    return requestId;
  }

  /** Whether retrying the same request with the same Idempotency-Key may succeed. */
  public boolean isRetryable() {
    return retryable;
  }

  /** HTTP status, or 0 when no response was received. */
  public int getStatusCode() {
    return statusCode;
  }

  /** Error type, e.g. {@code invalid_request_error}. */
  public String getType() {
    return type;
  }

  public String getDocUrl() {
    return docUrl;
  }

  /** Provider details when the error originated at a provider, else null. */
  public JsonNode getProvider() {
    return provider;
  }

  /** {@code error.details}, e.g. routing exclusions, else null. */
  public JsonNode getDetails() {
    return details;
  }

  /** Builder for exception fields (used by the SDK). */
  public static final class Builder {
    String code;
    String param;
    String requestId;
    boolean retryable;
    int statusCode;
    String type;
    String docUrl;
    JsonNode provider;
    JsonNode details;

    public Builder code(String v) { this.code = v; return this; }
    public Builder param(String v) { this.param = v; return this; }
    public Builder requestId(String v) { this.requestId = v; return this; }
    public Builder retryable(boolean v) { this.retryable = v; return this; }
    public Builder statusCode(int v) { this.statusCode = v; return this; }
    public Builder type(String v) { this.type = v; return this; }
    public Builder docUrl(String v) { this.docUrl = v; return this; }
    public Builder provider(JsonNode v) { this.provider = v; return this; }
    public Builder details(JsonNode v) { this.details = v; return this; }
  }
}

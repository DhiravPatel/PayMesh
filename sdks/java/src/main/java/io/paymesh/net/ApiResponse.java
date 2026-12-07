package io.paymesh.net;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.JsonNodeFactory;
import io.paymesh.exception.ApiException;
import io.paymesh.exception.PayMeshException;
import java.net.http.HttpHeaders;

/** Raw response data: status, headers, decoded JSON body (null when empty) and raw bytes. */
public final class ApiResponse {
  private final int statusCode;
  private final HttpHeaders headers;
  private final JsonNode body;
  private final byte[] rawBody;

  public ApiResponse(int statusCode, HttpHeaders headers, JsonNode body, byte[] rawBody) {
    this.statusCode = statusCode;
    this.headers = headers;
    this.body = body;
    this.rawBody = rawBody;
  }

  public int getStatusCode() {
    return statusCode;
  }

  public HttpHeaders getHeaders() {
    return headers;
  }

  public JsonNode getBody() {
    return body;
  }

  public byte[] getRawBody() {
    return rawBody.clone();
  }

  /**
   * The decoded JSON body, or an empty object when the body is empty.
   *
   * @throws ApiException with code {@code invalid_response} when a non-empty body is not JSON (for
   *     example an HTML page from a proxy): such a response must not decode into an empty object
   */
  public JsonNode jsonBodyOrEmpty() {
    if (body != null) {
      return body;
    }
    if (rawBody.length > 0) {
      throw new ApiException(
          "Invalid JSON in PayMesh response (HTTP " + statusCode + ")",
          new PayMeshException.Builder().code("invalid_response").requestId(getRequestId()).statusCode(statusCode),
          null);
    }
    return JsonNodeFactory.instance.objectNode();
  }

  public String getRequestId() {
    return headers.firstValue("PayMesh-Request-Id").orElse(null);
  }

  /** True when PayMesh replayed a stored response for the Idempotency-Key. */
  public boolean isIdempotentReplayed() {
    return headers.firstValue("PayMesh-Idempotent-Replayed").map("true"::equalsIgnoreCase).orElse(false);
  }
}

package io.paymesh.net;

import com.fasterxml.jackson.databind.JsonNode;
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

  public String getRequestId() {
    return headers.firstValue("PayMesh-Request-Id").orElse(null);
  }

  /** True when PayMesh replayed a stored response for the Idempotency-Key. */
  public boolean isIdempotentReplayed() {
    return headers.firstValue("PayMesh-Idempotent-Replayed").map("true"::equalsIgnoreCase).orElse(false);
  }
}

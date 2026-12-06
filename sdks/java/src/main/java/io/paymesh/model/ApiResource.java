package io.paymesh.model;

import com.fasterxml.jackson.annotation.JsonIgnore;
import com.fasterxml.jackson.databind.JsonNode;
import io.paymesh.net.ApiResponse;

/**
 * Base of API objects. Keeps the raw JSON (so fields and enum values newer than this SDK remain
 * reachable) and the HTTP response metadata.
 */
public abstract class ApiResource {
  @JsonIgnore private transient JsonNode rawJson;
  @JsonIgnore private transient ApiResponse lastResponse;

  /** The object exactly as returned by the API. */
  public JsonNode getRawJson() {
    return rawJson;
  }

  /** HTTP metadata (request ID, idempotent replay flag); null for nested objects. */
  public ApiResponse getLastResponse() {
    return lastResponse;
  }

  /** Used by the SDK after deserialisation. */
  public void attach(JsonNode raw, ApiResponse response) {
    this.rawJson = raw;
    this.lastResponse = response;
  }

  /** Raw string value of a top-level field (e.g. an unknown status), or null. */
  public String getRawString(String field) {
    JsonNode v = rawJson == null ? null : rawJson.get(field);
    return v == null || v.isNull() ? null : v.asText();
  }
}

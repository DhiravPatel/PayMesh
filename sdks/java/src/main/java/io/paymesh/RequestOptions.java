package io.paymesh;

import java.time.Duration;
import java.util.ArrayList;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/**
 * Per-request options. Without an explicit idempotency key the SDK generates a UUID v4 for every
 * mutating call and reuses it for that call's automatic retries.
 */
public final class RequestOptions {
  /** No overrides. */
  public static final RequestOptions NONE = builder().build();

  private final String idempotencyKey;
  private final String apiVersion;
  private final String tenant;
  private final Duration timeout;
  private final Integer maxRetries;
  private final Map<String, String> headers;
  private final List<String> expand;

  private RequestOptions(Builder b) {
    this.idempotencyKey = b.idempotencyKey;
    this.apiVersion = b.apiVersion;
    this.tenant = b.tenant;
    this.timeout = b.timeout;
    this.maxRetries = b.maxRetries;
    this.headers = Collections.unmodifiableMap(new LinkedHashMap<>(b.headers));
    this.expand = Collections.unmodifiableList(new ArrayList<>(b.expand));
  }

  public static Builder builder() {
    return new Builder();
  }

  public String getIdempotencyKey() {
    return idempotencyKey;
  }

  public String getApiVersion() {
    return apiVersion;
  }

  /** {@code PayMesh-Tenant} for this request, or null to use the client default. */
  public String getTenant() {
    return tenant;
  }

  public Duration getTimeout() {
    return timeout;
  }

  public Integer getMaxRetries() {
    return maxRetries;
  }

  public Map<String, String> getHeaders() {
    return headers;
  }

  public List<String> getExpand() {
    return expand;
  }

  /** Builder for {@link RequestOptions}. */
  public static final class Builder {
    private String idempotencyKey;
    private String apiVersion;
    private String tenant;
    private Duration timeout;
    private Integer maxRetries;
    private final Map<String, String> headers = new LinkedHashMap<>();
    private final List<String> expand = new ArrayList<>();

    /** Your own key (max 255 chars), e.g. {@code order_12345-attempt-1}. */
    public Builder idempotencyKey(String v) {
      this.idempotencyKey = v;
      return this;
    }

    /** {@code PayMesh-Version} override for this request. */
    public Builder apiVersion(String v) {
      this.apiVersion = v;
      return this;
    }

    /** {@code PayMesh-Tenant} for this request (platform act-as; needs {@code platform:act_as}). */
    public Builder tenant(String v) {
      this.tenant = v;
      return this;
    }

    /** Timeout override for each attempt of this request, response body included (null: client default). */
    public Builder timeout(Duration v) {
      this.timeout = v == null ? null : PayMeshClient.Builder.positive(v, "timeout");
      return this;
    }

    /** Retries for this request (overrides the client's maxRetries). */
    public Builder maxRetries(int v) {
      if (v < 0) {
        throw new IllegalArgumentException("maxRetries must be >= 0");
      }
      this.maxRetries = v;
      return this;
    }

    public Builder header(String name, String value) {
      this.headers.put(name, value);
      return this;
    }

    /** Adds {@code expand[]=...} (e.g. attempts, refunds). */
    public Builder expand(String... fields) {
      Collections.addAll(this.expand, fields);
      return this;
    }

    public RequestOptions build() {
      return new RequestOptions(this);
    }
  }
}

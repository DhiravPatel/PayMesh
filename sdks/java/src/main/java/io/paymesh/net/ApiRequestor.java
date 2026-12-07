package io.paymesh.net;

import com.fasterxml.jackson.core.JsonProcessingException;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import io.paymesh.RequestOptions;
import io.paymesh.exception.ApiException;
import io.paymesh.exception.AuthenticationException;
import io.paymesh.exception.ConnectionException;
import io.paymesh.exception.IdempotencyException;
import io.paymesh.exception.InvalidRequestException;
import io.paymesh.exception.PayMeshException;
import io.paymesh.exception.PaymentException;
import io.paymesh.exception.PermissionException;
import io.paymesh.exception.RateLimitException;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.net.http.HttpTimeoutException;
import java.nio.charset.StandardCharsets;
import java.security.SecureRandom;
import java.time.Duration;
import java.time.ZonedDateTime;
import java.time.format.DateTimeFormatter;
import java.time.format.DateTimeParseException;
import java.util.Arrays;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.ExecutionException;
import java.util.concurrent.ThreadLocalRandom;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;

/**
 * Sends requests with authentication, versioning, idempotency keys and retries (spec 13.1).
 *
 * <p>Only connection errors (including timeouts: the reused Idempotency-Key makes a retry safe),
 * 409 {@code idempotency_request_in_progress}, 429 and 5xx are retried, at most {@code maxRetries}
 * times, with exponential backoff and full jitter (500 ms base, 8 s cap), honouring a
 * {@code Retry-After} of up to 60 s. Other 4xx responses are never retried.
 *
 * <p>The timeout of an attempt (10 s for GET, 30 s otherwise, or the per-request override) bounds
 * the whole exchange, response body included.
 */
public final class ApiRequestor {
  private static final List<String> MUTATING = Arrays.asList("POST", "PATCH", "PUT", "DELETE");
  private static final List<String> IDEMPOTENCY_CODES =
      Arrays.asList("idempotency_key_required", "idempotency_key_reused", "idempotency_request_in_progress");
  private static final long BASE_DELAY_MS = 500;
  private static final long MAX_DELAY_MS = 8_000;
  private static final long MAX_RETRY_AFTER_MS = 60_000;

  private final String apiKey;
  private final String baseUrl;
  private final String apiVersion;
  private final String tenant;
  private final int maxRetries;
  private final Duration readTimeout;
  private final Duration writeTimeout;
  private final HttpClient http;
  private final Sleeper sleeper;
  private final Map<String, String> defaultHeaders;
  private final String userAgent;
  private final String clientHeader;
  private final ObjectMapper mapper = Json.MAPPER;

  public ApiRequestor(
      String apiKey,
      String baseUrl,
      String apiVersion,
      String tenant,
      int maxRetries,
      Duration readTimeout,
      Duration writeTimeout,
      HttpClient http,
      Sleeper sleeper,
      Map<String, String> defaultHeaders,
      String userAgent,
      String clientHeader) {
    this.apiKey = apiKey;
    this.baseUrl = normaliseBaseUrl(baseUrl);
    this.apiVersion = apiVersion;
    this.tenant = tenant;
    this.maxRetries = maxRetries;
    this.readTimeout = readTimeout;
    this.writeTimeout = writeTimeout;
    this.http = http;
    this.sleeper = sleeper;
    this.defaultHeaders = new LinkedHashMap<>(defaultHeaders);
    this.userAgent = userAgent;
    this.clientHeader = clientHeader;
  }

  public ObjectMapper mapper() {
    return mapper;
  }

  /** Strips trailing slashes and a trailing {@code /v1}: routes already start with {@code /v1}. */
  static String normaliseBaseUrl(String url) {
    String u = url.trim().replaceAll("/+$", "");
    if (u.endsWith("/v1")) {
      u = u.substring(0, u.length() - 3);
    }
    return u;
  }

  /**
   * JSON request. For GET/DELETE {@code params} become the query string; otherwise they are the
   * JSON body (any Jackson-serialisable value; a {@code Map} is typical).
   */
  public ApiResponse request(String method, String path, Object params, RequestOptions opts) {
    String m = method.toUpperCase(Locale.ROOT);
    Map<String, Object> query = new LinkedHashMap<>();
    byte[] body = null;
    if (m.equals("GET") || m.equals("DELETE")) {
      if (params != null) {
        query.putAll(toMap(params));
      }
    } else {
      try {
        Object payload = params == null ? new LinkedHashMap<String, Object>() : params;
        body = mapper.writeValueAsBytes(payload);
      } catch (JsonProcessingException e) {
        throw new IllegalArgumentException("Could not serialise request parameters", e);
      }
    }
    if (!opts.getExpand().isEmpty()) {
      query.put("expand", opts.getExpand());
    }
    return send(m, path, query, body, "application/json", opts);
  }

  /** multipart/form-data upload (POST /v1/admin/files). */
  public ApiResponse requestMultipart(
      String path, Map<String, String> fields, String fileField, String fileName, byte[] contents, String contentType, RequestOptions opts) {
    String boundary = "paymesh-" + Long.toHexString(new SecureRandom().nextLong()) + Long.toHexString(System.nanoTime());
    ByteArrayOutputStream out = new ByteArrayOutputStream();
    for (Map.Entry<String, String> f : fields.entrySet()) {
      write(out, "--" + boundary + "\r\nContent-Disposition: form-data; name=\"" + quote(f.getKey()) + "\"\r\n\r\n" + f.getValue() + "\r\n");
    }
    write(out, "--" + boundary + "\r\nContent-Disposition: form-data; name=\"" + quote(fileField) + "\"; filename=\"" + quote(fileName)
        + "\"\r\nContent-Type: " + contentType + "\r\n\r\n");
    out.write(contents, 0, contents.length);
    write(out, "\r\n--" + boundary + "--\r\n");
    return send("POST", path, new LinkedHashMap<>(), out.toByteArray(), "multipart/form-data; boundary=" + boundary, opts);
  }

  @SuppressWarnings("unchecked")
  private Map<String, Object> toMap(Object params) {
    if (params instanceof Map) {
      return (Map<String, Object>) params;
    }
    return mapper.convertValue(params, Map.class);
  }

  private ApiResponse send(String method, String path, Map<String, Object> query, byte[] body, String contentType, RequestOptions opts) {
    String qs = QueryEncoder.encode(query);
    URI uri = URI.create(baseUrl + path + (qs.isEmpty() ? "" : (path.contains("?") ? "&" : "?") + qs));
    String idempotencyKey = opts.getIdempotencyKey() != null
        ? opts.getIdempotencyKey()
        : (MUTATING.contains(method) ? UUID.randomUUID().toString() : null);
    int retries = opts.getMaxRetries() != null ? opts.getMaxRetries() : maxRetries;
    Duration timeout = opts.getTimeout() != null ? opts.getTimeout() : (method.equals("GET") ? readTimeout : writeTimeout);

    String tenantHeader = opts.getTenant() != null ? opts.getTenant() : tenant;

    for (int attempt = 0; ; attempt++) {
      HttpRequest.Builder rb = HttpRequest.newBuilder(uri)
          .timeout(timeout)
          .header("Authorization", "Bearer " + apiKey)
          .header("Accept", "application/json")
          .header("PayMesh-Version", opts.getApiVersion() != null ? opts.getApiVersion() : apiVersion)
          .header("User-Agent", userAgent)
          .header("PayMesh-Client", clientHeader);
      Map<String, String> headers = new LinkedHashMap<>(defaultHeaders);
      headers.putAll(opts.getHeaders());
      headers.forEach(rb::setHeader);
      if (tenantHeader != null && !tenantHeader.isEmpty()) {
        rb.setHeader("PayMesh-Tenant", tenantHeader);
      }
      if (idempotencyKey != null) {
        rb.setHeader("Idempotency-Key", idempotencyKey);
      }
      if (body != null) {
        rb.setHeader("Content-Type", contentType);
        rb.method(method, HttpRequest.BodyPublishers.ofByteArray(body));
      } else {
        rb.method(method, HttpRequest.BodyPublishers.noBody());
      }

      HttpResponse<byte[]> response;
      try {
        response = exchange(rb.build(), timeout);
      } catch (IOException e) {
        if (attempt < retries) {
          pause(backoff(attempt));
          continue;
        }
        String what = e instanceof HttpTimeoutException
            ? "PayMesh request timed out after " + timeout.toMillis() + " ms (" + method + " " + path + ")"
            : "Could not connect to PayMesh (" + method + " " + path + ")";
        throw new ConnectionException(
            what + ": " + e,
            new PayMeshException.Builder().code("connection_error").retryable(true),
            e);
      }

      int status = response.statusCode();
      byte[] raw = response.body() == null ? new byte[0] : response.body();
      JsonNode json = parse(raw);
      ApiResponse apiResponse = new ApiResponse(status, response.headers(), json, raw);
      if (status >= 200 && status < 300) {
        return apiResponse;
      }
      JsonNode error = json != null && json.path("error").isObject() ? json.get("error") : null;
      String code = text(error, "code");
      boolean retry = status == 429 || status >= 500 || (status == 409 && "idempotency_request_in_progress".equals(code));
      if (retry && attempt < retries) {
        Duration ra = retryAfter(response.headers().firstValue("Retry-After").orElse(null), System.currentTimeMillis());
        pause(ra != null ? ra : backoff(attempt));
        continue;
      }
      throw toException(status, error, apiResponse);
    }
  }

  /**
   * Sends one attempt. {@link HttpRequest#timeout} only bounds the wait for the response headers,
   * so a body that stalls after them would block past the timeout; the deadline here covers the
   * whole exchange. A timed-out attempt surfaces as {@link HttpTimeoutException}.
   */
  private HttpResponse<byte[]> exchange(HttpRequest request, Duration timeout) throws IOException {
    CompletableFuture<HttpResponse<byte[]>> future = http.sendAsync(request, HttpResponse.BodyHandlers.ofByteArray());
    try {
      return future.get(timeout.toNanos(), TimeUnit.NANOSECONDS);
    } catch (TimeoutException e) {
      future.cancel(true);
      HttpTimeoutException t = new HttpTimeoutException("request timed out");
      t.initCause(e);
      throw t;
    } catch (ExecutionException e) {
      Throwable cause = e.getCause() != null ? e.getCause() : e;
      if (cause instanceof IOException) {
        throw (IOException) cause;
      }
      if (cause instanceof RuntimeException) {
        throw (RuntimeException) cause;
      }
      if (cause instanceof Error) {
        throw (Error) cause;
      }
      throw new IOException(cause);
    } catch (InterruptedException e) {
      future.cancel(true);
      Thread.currentThread().interrupt();
      throw new ConnectionException("Interrupted", new PayMeshException.Builder().code("connection_error"), e);
    }
  }

  private JsonNode parse(byte[] raw) {
    if (raw.length == 0) {
      return null;
    }
    try {
      return mapper.readTree(raw);
    } catch (IOException e) {
      return null;
    }
  }

  private void pause(Duration d) {
    try {
      sleeper.sleep(d);
    } catch (InterruptedException e) {
      Thread.currentThread().interrupt();
      throw new ConnectionException("Interrupted while waiting to retry", new PayMeshException.Builder().code("connection_error"), e);
    }
  }

  private static Duration backoff(int attempt) {
    return backoff(attempt, ThreadLocalRandom.current().nextDouble());
  }

  /** Exponential backoff with full jitter: {@code random} (in [0, 1)) times min(8 s, 500 ms * 2^attempt). */
  static Duration backoff(int attempt, double random) {
    long cap = Math.min(MAX_DELAY_MS, BASE_DELAY_MS << Math.min(Math.max(attempt, 0), 20));
    return Duration.ofMillis((long) (random * cap));
  }

  /**
   * Parses {@code Retry-After} (delta-seconds or HTTP-date). Returns null when absent, malformed or
   * longer than 60 s: the caller then falls back to the jittered backoff.
   */
  static Duration retryAfter(String value, long nowMillis) {
    String v = value == null ? "" : value.trim();
    if (v.isEmpty()) {
      return null;
    }
    long ms;
    if (v.matches("\\d{1,9}(\\.\\d+)?")) {
      ms = (long) (Double.parseDouble(v) * 1000);
    } else {
      try {
        ZonedDateTime at = ZonedDateTime.parse(v, DateTimeFormatter.RFC_1123_DATE_TIME);
        ms = Math.max(0, at.toInstant().toEpochMilli() - nowMillis);
      } catch (DateTimeParseException ignored) {
        return null;
      }
    }
    return ms > MAX_RETRY_AFTER_MS ? null : Duration.ofMillis(ms);
  }

  /** Maps the PayMesh error envelope (04 §4.2) to a typed exception. */
  static PayMeshException toException(int status, JsonNode error, ApiResponse response) {
    String code = text(error, "code");
    String type = text(error, "type");
    String message = text(error, "message");
    String requestId = text(error, "request_id");
    boolean retryable = error != null && error.has("retryable")
        ? error.get("retryable").asBoolean()
        : status == 429 || status >= 500 || "idempotency_request_in_progress".equals(code);
    PayMeshException.Builder b = new PayMeshException.Builder()
        .code(code)
        .type(type)
        .param(text(error, "param"))
        .requestId(requestId != null ? requestId : response.getRequestId())
        .retryable(retryable)
        .statusCode(status)
        .docUrl(text(error, "doc_url"))
        .provider(error != null && error.path("provider").isObject() ? error.get("provider") : null)
        .details(error != null && error.has("details") && !error.get("details").isNull() ? error.get("details") : null);
    String msg = message != null ? message : "PayMesh API error (HTTP " + status + ")";
    if (code != null && IDEMPOTENCY_CODES.contains(code)) {
      return new IdempotencyException(msg, b, null);
    }
    if (status == 401 || "authentication_error".equals(type)) {
      return new AuthenticationException(msg, b, null);
    }
    if (status == 403 || "permission_error".equals(type)) {
      return new PermissionException(msg, b, null);
    }
    if (status == 429 || "rate_limit_error".equals(type)) {
      return new RateLimitException(msg, b, null);
    }
    if (status == 402 || "payment_error".equals(type)) {
      return new PaymentException(msg, b, null);
    }
    if ("invalid_request_error".equals(type) || status == 400 || status == 404 || status == 409 || status == 413 || status == 422) {
      return new InvalidRequestException(msg, b, null);
    }
    return new ApiException(msg, b, null);
  }

  private static String text(JsonNode node, String field) {
    if (node == null) {
      return null;
    }
    JsonNode v = node.get(field);
    return v == null || v.isNull() ? null : v.asText();
  }

  private static void write(ByteArrayOutputStream out, String s) {
    byte[] b = s.getBytes(StandardCharsets.UTF_8);
    out.write(b, 0, b.length);
  }

  private static String quote(String s) {
    return s.replace("\"", "%22").replace("\r", "").replace("\n", "");
  }
}

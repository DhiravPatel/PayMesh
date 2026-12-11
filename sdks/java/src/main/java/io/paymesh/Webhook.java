package io.paymesh;

import com.fasterxml.jackson.databind.JsonNode;
import io.paymesh.exception.SignatureVerificationException;
import io.paymesh.model.CustomerMessagePayload;
import io.paymesh.model.Event;
import io.paymesh.net.Json;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.security.InvalidKeyException;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.time.Clock;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;

/**
 * Webhook verification (spec 07 §7.2.2).
 *
 * <pre>
 * PayMesh-Signature: v1=&lt;hex HMAC-SHA256(secret, timestamp + "." + raw_body)&gt;[, v1=&lt;...&gt;]
 * PayMesh-Timestamp: &lt;unix seconds&gt;
 * </pre>
 *
 * Several {@code v1} values appear during secret rotation; any match is accepted. Timestamps more
 * than 300 s from now are rejected. After verifying, deduplicate on the event id (delivery is
 * at-least-once). Always pass the raw body bytes exactly as received.
 */
public final class Webhook {
  public static final long DEFAULT_TOLERANCE_SECONDS = 300;

  private Webhook() {}

  public static Event constructEvent(String payload, String signatureHeader, String timestampHeader, String secret) {
    return constructEvent(payload.getBytes(StandardCharsets.UTF_8), signatureHeader, timestampHeader, secret,
        DEFAULT_TOLERANCE_SECONDS, Clock.systemUTC());
  }

  public static Event constructEvent(byte[] payload, String signatureHeader, String timestampHeader, String secret) {
    return constructEvent(payload, signatureHeader, timestampHeader, secret, DEFAULT_TOLERANCE_SECONDS, Clock.systemUTC());
  }

  public static Event constructEvent(
      byte[] payload, String signatureHeader, String timestampHeader, String secret, long toleranceSeconds, Clock clock) {
    verifySignature(payload, signatureHeader, timestampHeader, secret, toleranceSeconds, clock);
    JsonNode node;
    try {
      node = Json.MAPPER.readTree(payload);
    } catch (IOException e) {
      throw new SignatureVerificationException("Webhook payload is not valid JSON", e);
    }
    if (node == null || !node.isObject()) {
      throw new SignatureVerificationException("Webhook payload is not a JSON object");
    }
    try {
      Event event = Json.MAPPER.treeToValue(node, Event.class);
      event.attach(node, null);
      return event;
    } catch (IOException e) {
      throw new SignatureVerificationException("Webhook payload is not an event", e);
    }
  }

  /**
   * Verifies a customer message posted to your message endpoint (signed exactly like a webhook,
   * with the endpoint's secret; {@code PayMesh-Event-Id} is the message id) and returns it.
   * Deduplicate on {@link CustomerMessagePayload#getId()}.
   */
  public static CustomerMessagePayload constructCustomerMessage(
      String payload, String signatureHeader, String timestampHeader, String secret) {
    return constructCustomerMessage(payload.getBytes(StandardCharsets.UTF_8), signatureHeader, timestampHeader, secret,
        DEFAULT_TOLERANCE_SECONDS, Clock.systemUTC());
  }

  public static CustomerMessagePayload constructCustomerMessage(
      byte[] payload, String signatureHeader, String timestampHeader, String secret) {
    return constructCustomerMessage(payload, signatureHeader, timestampHeader, secret, DEFAULT_TOLERANCE_SECONDS, Clock.systemUTC());
  }

  public static CustomerMessagePayload constructCustomerMessage(
      byte[] payload, String signatureHeader, String timestampHeader, String secret, long toleranceSeconds, Clock clock) {
    verifySignature(payload, signatureHeader, timestampHeader, secret, toleranceSeconds, clock);
    JsonNode node;
    try {
      node = Json.MAPPER.readTree(payload);
    } catch (IOException e) {
      throw new SignatureVerificationException("Customer message payload is not valid JSON", e);
    }
    if (node == null || !node.isObject()) {
      throw new SignatureVerificationException("Customer message payload is not a JSON object");
    }
    try {
      CustomerMessagePayload message = Json.MAPPER.treeToValue(node, CustomerMessagePayload.class);
      message.attach(node, null);
      return message;
    } catch (IOException e) {
      throw new SignatureVerificationException("Payload is not a customer message", e);
    }
  }

  /** Throws {@link SignatureVerificationException} unless the signature and timestamp are valid. */
  public static void verifySignature(
      byte[] payload, String signatureHeader, String timestampHeader, String secret, long toleranceSeconds, Clock clock) {
    if (secret == null || secret.isEmpty()) {
      throw new SignatureVerificationException("Webhook secret is empty");
    }
    String ts = timestampHeader == null ? "" : timestampHeader.trim();
    if (ts.isEmpty() || ts.length() > 12 || !ts.chars().allMatch(c -> c >= '0' && c <= '9')) {
      throw new SignatureVerificationException("Missing or invalid PayMesh-Timestamp header");
    }
    long timestamp = Long.parseLong(ts);
    long now = clock.instant().getEpochSecond();
    if (toleranceSeconds > 0 && Math.abs(now - timestamp) > toleranceSeconds) {
      throw new SignatureVerificationException("Webhook timestamp is outside the tolerance window");
    }
    List<byte[]> candidates = parseSignatures(signatureHeader);
    if (candidates.isEmpty()) {
      throw new SignatureVerificationException("No v1 signature in PayMesh-Signature header");
    }
    byte[] expected = hex(hmac(secret, ts, payload)).getBytes(StandardCharsets.US_ASCII);
    boolean match = false;
    for (byte[] c : candidates) {
      // Constant-time comparison; evaluate all candidates.
      match |= MessageDigest.isEqual(expected, c);
    }
    if (!match) {
      throw new SignatureVerificationException("No signature matches the expected signature");
    }
  }

  /** {@code v1=<hex>} header value for testing your webhook handler. */
  public static String generateTestSignatureHeader(byte[] payload, String secret, long timestamp) {
    return "v1=" + hex(hmac(secret, Long.toString(timestamp), payload));
  }

  private static List<byte[]> parseSignatures(String header) {
    List<byte[]> out = new ArrayList<>();
    if (header == null) {
      return out;
    }
    for (String part : header.split(",")) {
      String p = part.trim();
      if (!p.startsWith("v1=")) {
        continue;
      }
      String sig = p.substring(3).trim().toLowerCase(Locale.ROOT);
      if (sig.matches("[0-9a-f]{64}")) {
        out.add(sig.getBytes(StandardCharsets.US_ASCII));
      }
    }
    return out;
  }

  private static byte[] hmac(String secret, String timestamp, byte[] payload) {
    try {
      Mac mac = Mac.getInstance("HmacSHA256");
      mac.init(new SecretKeySpec(secret.getBytes(StandardCharsets.UTF_8), "HmacSHA256"));
      mac.update(timestamp.getBytes(StandardCharsets.UTF_8));
      mac.update((byte) '.');
      return mac.doFinal(payload);
    } catch (NoSuchAlgorithmException | InvalidKeyException e) {
      throw new IllegalStateException("HmacSHA256 unavailable", e);
    }
  }

  private static String hex(byte[] b) {
    StringBuilder sb = new StringBuilder(b.length * 2);
    for (byte x : b) {
      sb.append(Character.forDigit((x >> 4) & 0xf, 16)).append(Character.forDigit(x & 0xf, 16));
    }
    return sb.toString();
  }
}

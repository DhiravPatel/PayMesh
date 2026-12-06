package io.paymesh;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import io.paymesh.exception.SignatureVerificationException;
import io.paymesh.model.Event;
import io.paymesh.model.Payment;
import io.paymesh.model.PaymentStatus;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.CsvSource;

class WebhookTest {
  private static final String SECRET = "whsec_test_secret";
  private static final long TS = 1764399600L;
  private static final String PAYLOAD = "{\"id\":\"evt_01\",\"object\":\"event\",\"type\":\"payment.succeeded\",\"data\":{\"object\":"
      + "{\"id\":\"pay_01\",\"object\":\"payment\",\"status\":\"succeeded\",\"amount\":250000}}}";
  /** HMAC-SHA256("whsec_test_secret", "1764399600." + PAYLOAD), computed independently (Python hmac). */
  private static final String KNOWN_SIG = "d887d1945539f876490e33d8f0349a162d92069ba3aeb4247e3f48d6e676f327";

  private static Clock at(long epochSecond) {
    return Clock.fixed(Instant.ofEpochSecond(epochSecond), ZoneOffset.UTC);
  }

  private static byte[] bytes(String s) {
    return s.getBytes(StandardCharsets.UTF_8);
  }

  private static Event construct(String payload, String sig, String ts, String secret, long now) {
    return Webhook.constructEvent(bytes(payload), sig, ts, secret, 300, at(now));
  }

  @Test
  void matchesIndependentlyComputedSignature() {
    assertEquals("v1=" + KNOWN_SIG, Webhook.generateTestSignatureHeader(bytes(PAYLOAD), SECRET, TS));
  }

  @Test
  void acceptsValidSignature() {
    Event e = construct(PAYLOAD, "v1=" + KNOWN_SIG, Long.toString(TS), SECRET, TS + 10);
    assertEquals("evt_01", e.getId());
    assertEquals("payment.succeeded", e.getType());
    Payment p = e.getDataObjectAsPayment();
    assertEquals(PaymentStatus.SUCCEEDED, p.getStatus());
    assertEquals(250000L, p.getAmount());
  }

  @Test
  void acceptsAnyV1DuringRotation() {
    String old = Webhook.generateTestSignatureHeader(bytes(PAYLOAD), "whsec_old", TS);
    String header = old + ", v0=ignored, v1=" + KNOWN_SIG;
    assertEquals("evt_01", construct(PAYLOAD, header, Long.toString(TS), SECRET, TS).getId());
    assertEquals("evt_01", construct(PAYLOAD, header, Long.toString(TS), "whsec_old", TS).getId());
  }

  @Test
  void rejectsTamperedBody() {
    assertThrows(SignatureVerificationException.class,
        () -> construct(PAYLOAD.replace("succeeded", "failed"), "v1=" + KNOWN_SIG, Long.toString(TS), SECRET, TS));
  }

  @Test
  void rejectsWrongSecret() {
    assertThrows(SignatureVerificationException.class,
        () -> construct(PAYLOAD, "v1=" + KNOWN_SIG, Long.toString(TS), "whsec_other", TS));
  }

  @Test
  void rejectsStaleAndFutureTimestamps() {
    assertThrows(SignatureVerificationException.class,
        () -> construct(PAYLOAD, "v1=" + KNOWN_SIG, Long.toString(TS), SECRET, TS + 301));
    assertThrows(SignatureVerificationException.class,
        () -> construct(PAYLOAD, "v1=" + KNOWN_SIG, Long.toString(TS), SECRET, TS - 301));
    assertEquals("evt_01", construct(PAYLOAD, "v1=" + KNOWN_SIG, Long.toString(TS), SECRET, TS + 300).getId());
  }

  @ParameterizedTest
  @CsvSource(value = {
    "'', 1764399600",
    "'v0=abc, t=1', 1764399600",
    "v1=zzzz, 1764399600",
    "NULL, NULL",
    "v1=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa, yesterday",
    "v1=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa, -5",
  }, nullValues = "NULL")
  void rejectsMalformedHeaders(String sig, String ts) {
    assertThrows(SignatureVerificationException.class, () -> construct(PAYLOAD, sig, ts, SECRET, TS));
  }

  @Test
  void rejectsInvalidJsonAfterValidSignature() {
    String payload = "not json";
    String sig = Webhook.generateTestSignatureHeader(bytes(payload), SECRET, TS);
    assertThrows(SignatureVerificationException.class, () -> construct(payload, sig, Long.toString(TS), SECRET, TS));
  }
}

package io.paymesh;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.paymesh.exception.SignatureVerificationException;
import io.paymesh.model.Customer;
import io.paymesh.model.CustomerMessagePayload;
import io.paymesh.model.Event;
import io.paymesh.model.Payment;
import io.paymesh.model.PaymentMethodToken;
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
  void paymentMethodDetachedEvent() {
    String payload = "{\"id\":\"evt_02\",\"object\":\"event\",\"type\":\"payment_method.detached\",\"sequence\":2,"
        + "\"data\":{\"object\":{\"id\":\"pmt_01\",\"object\":\"payment_method\",\"type\":\"card\",\"customer_id\":\"cus_01\","
        + "\"card\":{\"brand\":\"visa\",\"last4\":\"4242\"},\"connection_id\":\"conn_01\","
        + "\"provider_token_kind\":\"provider_token\",\"portable\":false,\"status\":\"detached\",\"livemode\":true}}}";
    Event e = construct(payload, Webhook.generateTestSignatureHeader(bytes(payload), SECRET, TS), Long.toString(TS), SECRET, TS);
    assertEquals("payment_method.detached", e.getType());
    PaymentMethodToken pm = e.getDataObjectAsPaymentMethodToken();
    assertEquals("pmt_01", pm.getId());
    assertEquals("detached", pm.getStatus());
    assertEquals("cus_01", pm.getCustomerId());
    assertEquals("4242", pm.getCard().get("last4").asText());
    assertTrue(pm.isLivemode());
  }

  @Test
  void customerUpdatedEvent() {
    String payload = "{\"id\":\"evt_03\",\"object\":\"event\",\"type\":\"customer.updated\",\"sequence\":3,"
        + "\"data\":{\"object\":{\"id\":\"cus_01\",\"object\":\"customer\",\"email\":\"cu***@example.com\","
        + "\"livemode\":true},\"changed_fields\":[\"email\",\"phone\"],\"via\":\"customer_portal\"}}";
    Event e = construct(payload, Webhook.generateTestSignatureHeader(bytes(payload), SECRET, TS), Long.toString(TS), SECRET, TS);
    assertEquals("customer.updated", e.getType());
    Customer c = e.getDataObjectAsCustomer();
    assertEquals("cus_01", c.getId());
    assertEquals("cu***@example.com", c.getEmail());
    assertEquals(java.util.List.of("email", "phone"), e.getData().getChangedFields());
    assertEquals("customer_portal", e.getData().getVia());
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

  @Test
  void rejectsATamperedTimestamp() {
    assertThrows(SignatureVerificationException.class,
        () -> construct(PAYLOAD, "v1=" + KNOWN_SIG, Long.toString(TS + 1), SECRET, TS));
  }

  @Test
  void toleratesOddSpacingAndIgnoresUnknownSchemes() {
    assertEquals("evt_01", construct(PAYLOAD, " v0=deadbeef ,v1=" + KNOWN_SIG + ",  v2=abc ", Long.toString(TS), SECRET, TS).getId());
    assertEquals("evt_01", construct(PAYLOAD, "v1=" + KNOWN_SIG.toUpperCase(java.util.Locale.ROOT), Long.toString(TS), SECRET, TS).getId());
  }

  @Test
  void honoursACustomTolerance() {
    long old = TS - 1000;
    String sig = Webhook.generateTestSignatureHeader(bytes(PAYLOAD), SECRET, old);
    assertThrows(SignatureVerificationException.class, () -> construct(PAYLOAD, sig, Long.toString(old), SECRET, TS));
    assertEquals("evt_01", Webhook.constructEvent(bytes(PAYLOAD), sig, Long.toString(old), SECRET, 1200, at(TS)).getId());
  }

  @Test
  void rejectsAnEmptySecret() {
    assertThrows(SignatureVerificationException.class, () -> construct(PAYLOAD, "v1=" + KNOWN_SIG, Long.toString(TS), "", TS));
    assertThrows(SignatureVerificationException.class, () -> construct(PAYLOAD, "v1=" + KNOWN_SIG, Long.toString(TS), null, TS));
  }

  @Test
  void usesTheSystemClockByDefault() {
    long now = Instant.now().getEpochSecond();
    String sig = Webhook.generateTestSignatureHeader(bytes(PAYLOAD), SECRET, now);
    assertEquals("evt_01", Webhook.constructEvent(PAYLOAD, sig, Long.toString(now), SECRET).getId());
  }

  // ---------------------------------------------------------------- signatures made by the server

  /**
   * Produced once by the PayMesh server's own signer (internal/webhooks Sign / SignatureHeader, the
   * code that signs real deliveries) for two secrets in the server's whsec_ format: the active
   * secret first, then the previous secret during its rotation overlap (REQ-WHO-004). The body has
   * multi-byte UTF-8 and HTML characters to pin raw-byte hashing. The values were cross-checked
   * with the server's Verify and an independent HMAC implementation.
   */
  static final class ServerVector {
    static final String ACTIVE = "whsec_zOG3GM-bwN7Lckww8Nr4GC1dEQzGSHlYxxBS_4wDN2g";
    static final String PREVIOUS = "whsec_YIJQ-jG4P1hFELxoXuXMcK-fHHKv3T7m9-pv8ILXol8";
    static final long TS = 1764399600L;
    static final String BODY = "{\"id\":\"evt_01JDA7VECTOR0000000000000000\",\"object\":\"event\",\"type\":\"payment.succeeded\","
        + "\"api_version\":\"2026-12-01\",\"created_at\":\"2026-11-29T07:00:00.000Z\",\"livemode\":false,\"tenant_id\":\"ten_01JDVECTOR\","
        + "\"data\":{\"object\":{\"id\":\"pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4\",\"object\":\"payment\",\"order_id\":\"order_12345\","
        + "\"amount\":250000,\"currency\":\"INR\",\"status\":\"succeeded\",\"description\":\"Order ₹2,500.00 for Zoë\","
        + "\"metadata\":{\"note\":\"a/b <tag>\"}},\"previous_attributes\":{\"status\":\"requires_customer_action\"}},\"sequence\":4}";
    /** {@code PayMesh-Signature} during rotation, exactly as the server sends it. */
    static final String ROTATION_HEADER = "v1=0d826b0bad8d1fba249c126d9610a502ee4d3637db329b033802b6bb2791d061, "
        + "v1=5f60369467385c8f5bb49a062d84d2b8e5855dfdff71de70ec39982f29ca85bc";
    /** {@code PayMesh-Signature} once the overlap has ended (active secret only). */
    static final String SINGLE_HEADER = "v1=0d826b0bad8d1fba249c126d9610a502ee4d3637db329b033802b6bb2791d061";
  }

  @Test
  void serverVectorBodyIsTheExactByteSequenceThatWasSigned() {
    assertEquals(502, bytes(ServerVector.BODY).length);
  }

  @Test
  void verifiesServerSignaturesWithEitherSecretDuringRotation() {
    String ts = Long.toString(ServerVector.TS);
    for (String secret : new String[] {ServerVector.ACTIVE, ServerVector.PREVIOUS}) {
      Event e = construct(ServerVector.BODY, ServerVector.ROTATION_HEADER, ts, secret, ServerVector.TS);
      assertEquals("evt_01JDA7VECTOR0000000000000000", e.getId());
      assertEquals(Long.valueOf(4), e.getSequence());
      assertEquals("order_12345", e.getDataObjectAsPayment().getOrderId());
    }
    assertThrows(SignatureVerificationException.class,
        () -> construct(ServerVector.BODY, ServerVector.ROTATION_HEADER, ts, "whsec_some_other_secret", ServerVector.TS));
  }

  @Test
  void serverSingleSignatureAcceptsOnlyTheActiveSecretAfterTheOverlap() {
    String ts = Long.toString(ServerVector.TS);
    assertEquals("evt_01JDA7VECTOR0000000000000000",
        construct(ServerVector.BODY, ServerVector.SINGLE_HEADER, ts, ServerVector.ACTIVE, ServerVector.TS).getId());
    assertThrows(SignatureVerificationException.class,
        () -> construct(ServerVector.BODY, ServerVector.SINGLE_HEADER, ts, ServerVector.PREVIOUS, ServerVector.TS));
  }

  @Test
  void serverSignaturesHonourTheThreeHundredSecondTolerance() {
    String ts = Long.toString(ServerVector.TS);
    for (long now : new long[] {ServerVector.TS - 300, ServerVector.TS + 300}) {
      assertEquals("evt_01JDA7VECTOR0000000000000000",
          construct(ServerVector.BODY, ServerVector.ROTATION_HEADER, ts, ServerVector.ACTIVE, now).getId());
    }
    for (long now : new long[] {ServerVector.TS - 301, ServerVector.TS + 301}) {
      assertThrows(SignatureVerificationException.class,
          () -> construct(ServerVector.BODY, ServerVector.ROTATION_HEADER, ts, ServerVector.ACTIVE, now));
    }
    // A body re-serialised by a JSON library is not the signed byte sequence.
    assertThrows(SignatureVerificationException.class, () -> construct(
        ServerVector.BODY.replace("₹", "\\u20b9"), ServerVector.ROTATION_HEADER, ts, ServerVector.ACTIVE, ServerVector.TS));
  }

  @Test
  void testSignatureHelperMatchesTheServerSigner() {
    String[] serverSigs = ServerVector.ROTATION_HEADER.split(", ");
    assertEquals(serverSigs[0], Webhook.generateTestSignatureHeader(bytes(ServerVector.BODY), ServerVector.ACTIVE, ServerVector.TS));
    assertEquals(serverSigs[1], Webhook.generateTestSignatureHeader(bytes(ServerVector.BODY), ServerVector.PREVIOUS, ServerVector.TS));
    assertTrue(serverSigs[0].matches("v1=[0-9a-f]{64}"));
  }

  // ---------------------------------------------------------------- customer messages

  private static final String MESSAGE = "{\"id\":\"msg_01\",\"object\":\"customer_message\",\"kind\":\"payment_link\","
      + "\"channel\":\"whatsapp\",\"to\":\"+919800000000\",\"text\":\"Pay ₹2,500.00 to Shop: https://pay.example/l/1\","
      + "\"template\":\"payment_link\",\"variables\":{\"merchant\":\"Shop\",\"amount\":\"₹2,500.00\",\"url\":\"https://pay.example/l/1\"},"
      + "\"object_type\":\"payment_link\",\"object_id\":\"plink_1\",\"livemode\":false,\"created_at\":\"2026-12-10T00:00:00Z\"}";

  @Test
  void constructsASignedCustomerMessage() {
    String sig = Webhook.generateTestSignatureHeader(bytes(MESSAGE), SECRET, TS);
    CustomerMessagePayload m = Webhook.constructCustomerMessage(bytes(MESSAGE), sig, Long.toString(TS), SECRET, 300, at(TS + 5));
    assertEquals("msg_01", m.getId());
    assertEquals("whatsapp", m.getChannel());
    assertEquals("+919800000000", m.getTo());
    assertEquals("payment_link", m.getTemplate());
    assertEquals("₹2,500.00", m.getVariables().get("amount"));
    assertEquals("plink_1", m.getObjectId());
    assertEquals("msg_01", m.getRawString("id"));
  }

  @Test
  void rejectsACustomerMessageWithAWrongSignature() {
    String wrong = Webhook.generateTestSignatureHeader(bytes(MESSAGE), "whsec_other", TS);
    assertThrows(SignatureVerificationException.class,
        () -> Webhook.constructCustomerMessage(bytes(MESSAGE), wrong, Long.toString(TS), SECRET, 300, at(TS)));
    String sig = Webhook.generateTestSignatureHeader(bytes(MESSAGE), SECRET, TS);
    assertThrows(SignatureVerificationException.class, () -> Webhook.constructCustomerMessage(
        bytes(MESSAGE.replace("+919800000000", "+919811111111")), sig, Long.toString(TS), SECRET, 300, at(TS)));
  }
}

package io.paymesh;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.paymesh.model.Event;
import io.paymesh.model.Payment;
import io.paymesh.model.QRCode;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;

class QRCodeTest {
  private static final String OPEN =
      "{\"id\":\"qrc_1\",\"object\":\"qr_code\",\"status\":\"active\",\"usage\":\"multiple_use\",\"amount\":null,\"currency\":\"INR\","
        + "\"name\":\"Counter 1\",\"reference\":\"COUNTER-1\",\"connection_id\":\"conn_1\",\"provider\":\"sandbox\",\"upi_uri\":\"upi://pay?pa=x\","
        + "\"expires_at\":null,\"payments_count\":2,\"amount_received\":50000,\"metadata\":{},\"livemode\":false,"
        + "\"created_at\":\"2026-12-14T00:00:00.000Z\",\"updated_at\":\"2026-12-14T00:00:00.000Z\"}";
  private static final String CLOSED =
      "{\"id\":\"qrc_2\",\"object\":\"qr_code\",\"status\":\"closed\",\"usage\":\"single_use\",\"amount\":25000,\"currency\":\"INR\","
        + "\"name\":\"Invoice 7\",\"description\":\"Invoice 7\",\"reference\":\"INV-7\",\"customer_id\":\"cus_1\",\"connection_id\":\"conn_1\","
        + "\"provider\":\"razorpay\",\"image_url\":\"https://rzp.example/qr.png\",\"upi_uri\":\"upi://pay?pa=y\",\"svg\":\"<svg/>\","
        + "\"expires_at\":\"2026-12-15T00:00:00.000Z\",\"close_reason\":\"paid\",\"closed_at\":\"2026-12-14T00:05:00.000Z\",\"payments_count\":1,"
        + "\"amount_received\":25000,\"metadata\":{\"till\":\"1\"},\"livemode\":true,\"created_at\":\"2026-12-14T00:00:00.000Z\","
        + "\"updated_at\":\"2026-12-14T00:05:00.000Z\"}";

  private TestServer server;
  private PayMeshClient client;

  @BeforeEach
  void setUp() throws Exception {
    server = new TestServer();
    client = PayMeshClient.builder().apiKey("sk_test_123").baseUrl(server.url()).build();
  }

  @AfterEach
  void tearDown() {
    server.close();
  }

  /** An ordered map of {@code key, value, key, value...}. */
  private static Map<String, Object> map(Object... pairs) {
    Map<String, Object> m = new LinkedHashMap<>();
    for (int i = 0; i < pairs.length; i += 2) {
      m.put((String) pairs[i], pairs[i + 1]);
    }
    return m;
  }

  private String line(int i) {
    TestServer.Recorded r = server.request(i);
    return r.method + " " + r.path + (r.rawQuery == null ? "" : "?" + r.rawQuery);
  }

  @Test
  void qrCodes() {
    server.json(201, CLOSED)
        .json(201, OPEN)
        .json(200, CLOSED)
        .json(200, "{\"object\":\"list\",\"data\":[" + OPEN + "],\"has_more\":true,\"next_cursor\":\"qrc_1\"}")
        .json(200, "{\"object\":\"list\",\"data\":[" + OPEN + "],\"has_more\":false,\"next_cursor\":\"qrc_1\"}")
        .json(200, CLOSED)
        .json(200, OPEN)
        .json(200, OPEN);
    QRCode q = client.qrCodes().create(map("usage", "single_use", "amount", 25000, "currency", "INR", "name", "Invoice 7",
        "description", "Invoice 7", "reference", "INV-7", "customer_id", "cus_1", "connection_id", "conn_1",
        "expires_at", "2027-01-31T00:00:00.000Z", "metadata", map("till", "1")), RequestOptions.builder().idempotencyKey("qr-1").build());
    assertEquals("qrc_2", q.getId());
    assertEquals("qr_code", q.getObject());
    assertEquals("closed", q.getStatus());
    assertEquals("single_use", q.getUsage());
    assertEquals(25000L, q.getAmount());
    assertEquals("INR", q.getCurrency());
    assertEquals("Invoice 7", q.getName());
    assertEquals("Invoice 7", q.getDescription());
    assertEquals("INV-7", q.getReference());
    assertEquals("cus_1", q.getCustomerId());
    assertEquals("conn_1", q.getConnectionId());
    assertEquals("razorpay", q.getProvider());
    assertEquals("https://rzp.example/qr.png", q.getImageUrl());
    assertEquals("upi://pay?pa=y", q.getUpiUri());
    assertEquals("<svg/>", q.getSvg());
    assertEquals("2026-12-15T00:00:00.000Z", q.getExpiresAt());
    assertEquals("paid", q.getCloseReason());
    assertEquals("2026-12-14T00:05:00.000Z", q.getClosedAt());
    assertNull(q.getFailureMessage());
    assertEquals(1, q.getPaymentsCount());
    assertEquals(25000L, q.getAmountReceived());
    assertEquals("1", q.getMetadata().get("till"));
    assertTrue(q.isLivemode());
    assertEquals("2026-12-14T00:00:00.000Z", q.getCreatedAt());
    assertEquals("2026-12-14T00:05:00.000Z", q.getUpdatedAt());

    QRCode open = client.qrCodes().create(map("currency", "INR"));
    assertNull(open.getAmount());
    assertNull(open.getExpiresAt());
    assertNull(open.getSvg());
    assertFalse(open.isLivemode());
    assertEquals("<svg/>", client.qrCodes().retrieve("qrc_2").getSvg());
    List<QRCode> all = new ArrayList<>();
    client.qrCodes().list(map("status", "active", "usage", "multiple_use", "reference", "COUNTER-1", "limit", 1)).autoPagingIterable().forEach(all::add);
    assertEquals(2, all.size());
    assertEquals(2, all.get(0).getPaymentsCount());
    assertEquals(50000L, all.get(0).getAmountReceived());
    client.qrCodes().close("qrc_2");
    client.qrCodes().testPayment("qrc_1", map("amount", 25000));
    client.qrCodes().testPayment("qrc_1", null);

    assertEquals("POST /v1/qr_codes", line(0));
    assertEquals("{\"usage\":\"single_use\",\"amount\":25000,\"currency\":\"INR\",\"name\":\"Invoice 7\",\"description\":\"Invoice 7\","
        + "\"reference\":\"INV-7\",\"customer_id\":\"cus_1\",\"connection_id\":\"conn_1\",\"expires_at\":\"2027-01-31T00:00:00.000Z\","
        + "\"metadata\":{\"till\":\"1\"}}", server.request(0).body);
    assertEquals("qr-1", server.request(0).header("Idempotency-Key"));
    assertEquals("POST /v1/qr_codes", line(1));
    assertEquals("{\"currency\":\"INR\"}", server.request(1).body);
    assertTrue(server.request(1).header("Idempotency-Key") != null);
    assertEquals("GET /v1/qr_codes/qrc_2", line(2));
    assertNull(server.request(2).header("Idempotency-Key"));
    assertEquals("GET /v1/qr_codes?status=active&usage=multiple_use&reference=COUNTER-1&limit=1", line(3));
    assertEquals("GET /v1/qr_codes?status=active&usage=multiple_use&reference=COUNTER-1&limit=1&starting_after=qrc_1", line(4));
    assertNull(server.request(4).header("Idempotency-Key"));
    assertEquals("POST /v1/qr_codes/qrc_2/close", line(5));
    assertEquals("{}", server.request(5).body);
    assertTrue(server.request(5).header("Idempotency-Key") != null);
    assertEquals("POST /v1/qr_codes/qrc_1/test_payment", line(6));
    assertEquals("{\"amount\":25000}", server.request(6).body);
    assertTrue(server.request(6).header("Idempotency-Key") != null);
    assertEquals("POST /v1/qr_codes/qrc_1/test_payment", line(7));
    assertEquals("{}", server.request(7).body);
  }

  @Test
  void paymentsOfACode() {
    server.json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"pay_1\",\"object\":\"payment\",\"order_id\":\"COUNTER-1/pay_x\",\"amount\":100,"
        + "\"currency\":\"INR\",\"status\":\"succeeded\",\"qr_code_id\":\"qrc_1\"}],\"has_more\":false,\"next_cursor\":null}");
    Payment p = client.payments().list(map("qr_code_id", "qrc_1")).getData().get(0);
    assertEquals("qrc_1", p.getQrCodeId());
    assertEquals("GET /v1/payments?qr_code_id=qrc_1", line(0));
  }

  @Test
  void events() {
    Event created = event("qr_code.created", OPEN);
    assertEquals("qr_code.created", created.getType());
    assertNull(created.getDataObjectAsQRCode().getAmount());
    Event closed = event("qr_code.closed", CLOSED);
    assertEquals("qr_code.closed", closed.getType());
    assertEquals("paid", closed.getDataObjectAsQRCode().getCloseReason());
  }

  private static Event event(String type, String object) {
    long ts = 1764399600L;
    byte[] payload = ("{\"id\":\"evt_1\",\"object\":\"event\",\"type\":\"" + type + "\",\"data\":{\"object\":" + object + "}}")
        .getBytes(StandardCharsets.UTF_8);
    return Webhook.constructEvent(payload, Webhook.generateTestSignatureHeader(payload, "whsec_x", ts), Long.toString(ts), "whsec_x",
        300, Clock.fixed(Instant.ofEpochSecond(ts), ZoneOffset.UTC));
  }
}

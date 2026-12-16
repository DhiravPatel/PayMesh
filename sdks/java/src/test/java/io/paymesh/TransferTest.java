package io.paymesh;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.paymesh.model.Event;
import io.paymesh.model.Transfer;
import io.paymesh.model.TransferRecipient;
import io.paymesh.model.TransferReversal;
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

class TransferTest {
  private static final String RECIPIENT =
      "{\"id\":\"trcp_1\",\"object\":\"transfer_recipient\",\"connection_id\":\"conn_1\",\"provider_account_id\":\"acc_GRWKk7qQsLnDjX\","
        + "\"name\":\"Seller A\",\"reference\":\"seller-a\",\"status\":\"active\",\"metadata\":{\"tier\":\"gold\"},\"livemode\":true,"
        + "\"created_at\":\"2026-12-15T00:00:00.000Z\",\"updated_at\":\"2026-12-16T00:00:00.000Z\"}";
  private static final String RECIPIENT_PLAIN =
      "{\"id\":\"trcp_2\",\"object\":\"transfer_recipient\",\"connection_id\":\"conn_1\",\"provider_account_id\":\"acc_2\","
        + "\"name\":\"Seller B\",\"status\":\"disabled\",\"metadata\":{},\"livemode\":false,"
        + "\"created_at\":\"2026-12-15T00:00:00.000Z\",\"updated_at\":\"2026-12-15T00:00:00.000Z\"}";
  private static final String PROCESSED =
      "{\"id\":\"xfr_1\",\"object\":\"transfer\",\"payment_id\":\"pay_1\",\"recipient_id\":\"trcp_1\",\"amount\":60000,"
        + "\"currency\":\"INR\",\"status\":\"partially_reversed\",\"amount_reversed\":20000,\"on_hold\":true,"
        + "\"hold_until\":\"2027-01-15T00:00:00.000Z\",\"settlement_status\":\"on_hold\",\"description\":\"Order 1042\","
        + "\"metadata\":{\"order\":\"1042\"},\"livemode\":true,\"created_at\":\"2026-12-15T00:00:00.000Z\","
        + "\"processed_at\":\"2026-12-15T00:01:00.000Z\"}";
  private static final String FAILED =
      "{\"id\":\"xfr_2\",\"object\":\"transfer\",\"payment_id\":\"pay_1\",\"recipient_id\":\"trcp_2\",\"amount\":30000,"
        + "\"currency\":\"INR\",\"status\":\"failed\",\"amount_reversed\":0,\"on_hold\":false,\"hold_until\":null,"
        + "\"failure_code\":\"provider_unconfirmed\",\"failure_message\":\"The provider never confirmed the transfer\","
        + "\"metadata\":{},\"livemode\":false,\"created_at\":\"2026-12-15T00:00:00.000Z\"}";
  private static final String REVERSAL =
      "{\"id\":\"xfrv_1\",\"object\":\"transfer_reversal\",\"transfer_id\":\"xfr_1\",\"amount\":20000,\"status\":\"succeeded\","
        + "\"livemode\":true,\"created_at\":\"2026-12-16T00:00:00.000Z\"}";
  private static final String REVERSAL_FAILED =
      "{\"id\":\"xfrv_2\",\"object\":\"transfer_reversal\",\"transfer_id\":\"xfr_1\",\"amount\":40000,\"status\":\"failed\","
        + "\"failure_message\":\"The recipient's balance is too low\",\"livemode\":true,\"created_at\":\"2026-12-16T00:02:00.000Z\"}";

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
  void transferRecipients() {
    server.json(201, RECIPIENT)
        .json(200, RECIPIENT_PLAIN)
        .json(200, "{\"object\":\"list\",\"data\":[" + RECIPIENT + "],\"has_more\":true,\"next_cursor\":\"trcp_1\"}")
        .json(200, "{\"object\":\"list\",\"data\":[" + RECIPIENT_PLAIN + "],\"has_more\":false,\"next_cursor\":null}")
        .json(200, RECIPIENT_PLAIN)
        .json(200, RECIPIENT);
    TransferRecipient r = client.transferRecipients().create(map("provider_account_id", "acc_GRWKk7qQsLnDjX", "name", "Seller A",
        "reference", "seller-a", "connection_id", "conn_1", "metadata", map("tier", "gold")),
        RequestOptions.builder().idempotencyKey("rcp-1").build());
    assertEquals("trcp_1", r.getId());
    assertEquals("transfer_recipient", r.getObject());
    assertEquals("conn_1", r.getConnectionId());
    assertEquals("acc_GRWKk7qQsLnDjX", r.getProviderAccountId());
    assertEquals("Seller A", r.getName());
    assertEquals("seller-a", r.getReference());
    assertEquals("active", r.getStatus());
    assertEquals("gold", r.getMetadata().get("tier"));
    assertTrue(r.isLivemode());
    assertEquals("2026-12-15T00:00:00.000Z", r.getCreatedAt());
    assertEquals("2026-12-16T00:00:00.000Z", r.getUpdatedAt());

    TransferRecipient plain = client.transferRecipients().retrieve("trcp_2");
    assertNull(plain.getReference());
    assertEquals("disabled", plain.getStatus());
    assertFalse(plain.isLivemode());

    List<TransferRecipient> all = new ArrayList<>();
    client.transferRecipients().list(map("status", "active", "reference", "seller-a", "limit", 1))
        .autoPagingIterable().forEach(all::add);
    assertEquals(2, all.size());
    assertEquals("trcp_1", all.get(0).getId());
    assertEquals("trcp_2", all.get(1).getId());

    client.transferRecipients().update("trcp_2", map("status", "disabled"));
    client.transferRecipients().update("trcp_1", map("name", "Seller A Ltd", "status", "active", "metadata", map("tier", "gold")),
        RequestOptions.builder().idempotencyKey("rcp-upd").build());

    assertEquals("POST /v1/transfer_recipients", line(0));
    assertEquals("{\"provider_account_id\":\"acc_GRWKk7qQsLnDjX\",\"name\":\"Seller A\",\"reference\":\"seller-a\","
        + "\"connection_id\":\"conn_1\",\"metadata\":{\"tier\":\"gold\"}}", server.request(0).body);
    assertEquals("rcp-1", server.request(0).header("Idempotency-Key"));
    assertEquals("GET /v1/transfer_recipients/trcp_2", line(1));
    assertNull(server.request(1).header("Idempotency-Key"));
    assertEquals("GET /v1/transfer_recipients?status=active&reference=seller-a&limit=1", line(2));
    assertEquals("GET /v1/transfer_recipients?status=active&reference=seller-a&limit=1&starting_after=trcp_1", line(3));
    assertNull(server.request(3).header("Idempotency-Key"));
    assertEquals("PATCH /v1/transfer_recipients/trcp_2", line(4));
    assertEquals("{\"status\":\"disabled\"}", server.request(4).body);
    assertNotNull(server.request(4).header("Idempotency-Key"));
    assertEquals("PATCH /v1/transfer_recipients/trcp_1", line(5));
    assertEquals("{\"name\":\"Seller A Ltd\",\"status\":\"active\",\"metadata\":{\"tier\":\"gold\"}}", server.request(5).body);
    assertEquals("rcp-upd", server.request(5).header("Idempotency-Key"));
  }

  @Test
  void transfers() {
    server.json(201, "{\"object\":\"list\",\"data\":[" + PROCESSED + "," + FAILED + "],\"has_more\":false,\"next_cursor\":null}")
        .json(201, "{\"object\":\"list\",\"data\":[" + FAILED + "],\"has_more\":false,\"next_cursor\":null}")
        .json(200, FAILED)
        .json(200, "{\"object\":\"list\",\"data\":[" + PROCESSED + "],\"has_more\":true,\"next_cursor\":\"xfr_1\"}")
        .json(200, "{\"object\":\"list\",\"data\":[" + FAILED + "],\"has_more\":false,\"next_cursor\":null}")
        .json(200, PROCESSED)
        .json(200, PROCESSED)
        .json(200, PROCESSED);
    PagedList<Transfer> made = client.transfers().create("pay_1", map("transfers", List.of(
        map("recipient_id", "trcp_1", "amount", 60000, "on_hold", true, "hold_until", "2027-01-15T00:00:00.000Z",
            "description", "Order 1042", "metadata", map("order", "1042")),
        map("recipient_id", "trcp_2", "amount", 30000))), RequestOptions.builder().idempotencyKey("split-1").build());
    assertEquals(2, made.getData().size());
    assertFalse(made.hasMore());
    assertNull(made.nextPage());
    assertEquals("req_hdr", made.getLastResponse().getRequestId());
    Transfer t = made.getData().get(0);
    assertEquals("xfr_1", t.getId());
    assertEquals("transfer", t.getObject());
    assertEquals("pay_1", t.getPaymentId());
    assertEquals("trcp_1", t.getRecipientId());
    assertEquals(60000L, t.getAmount());
    assertEquals("INR", t.getCurrency());
    assertEquals("partially_reversed", t.getStatus());
    assertEquals(20000L, t.getAmountReversed());
    assertTrue(t.isOnHold());
    assertEquals("2027-01-15T00:00:00.000Z", t.getHoldUntil());
    assertEquals("on_hold", t.getSettlementStatus());
    assertNull(t.getFailureCode());
    assertNull(t.getFailureMessage());
    assertEquals("Order 1042", t.getDescription());
    assertEquals("1042", t.getMetadata().get("order"));
    assertTrue(t.isLivemode());
    assertEquals("2026-12-15T00:00:00.000Z", t.getCreatedAt());
    assertEquals("2026-12-15T00:01:00.000Z", t.getProcessedAt());
    Transfer f = made.getData().get(1);
    assertEquals("failed", f.getStatus());
    assertEquals("provider_unconfirmed", f.getFailureCode());
    assertEquals("The provider never confirmed the transfer", f.getFailureMessage());
    assertFalse(f.isOnHold());
    assertNull(f.getHoldUntil());
    assertNull(f.getSettlementStatus());
    assertNull(f.getProcessedAt());
    assertEquals(0L, f.getAmountReversed());

    client.transfers().create("pay_2", map("transfers", List.of(map("recipient_id", "trcp_2", "amount", 30000))));
    assertEquals("failed", client.transfers().retrieve("xfr_2").getStatus());
    List<Transfer> all = new ArrayList<>();
    client.transfers().list(map("payment_id", "pay_1", "recipient_id", "trcp_1", "status", "processed", "limit", 1))
        .autoPagingIterable().forEach(all::add);
    assertEquals(2, all.size());
    assertEquals("xfr_2", all.get(1).getId());
    Transfer held = client.transfers().hold("xfr_1", map("hold_until", "2027-01-15T00:00:00.000Z"),
        RequestOptions.builder().idempotencyKey("hold-1").build());
    assertTrue(held.isOnHold());
    client.transfers().hold("xfr_1", null);
    client.transfers().release("xfr_1");

    assertEquals("POST /v1/payments/pay_1/transfers", line(0));
    assertEquals("{\"transfers\":[{\"recipient_id\":\"trcp_1\",\"amount\":60000,\"on_hold\":true,"
        + "\"hold_until\":\"2027-01-15T00:00:00.000Z\",\"description\":\"Order 1042\",\"metadata\":{\"order\":\"1042\"}},"
        + "{\"recipient_id\":\"trcp_2\",\"amount\":30000}]}", server.request(0).body);
    assertEquals("split-1", server.request(0).header("Idempotency-Key"));
    assertEquals("POST /v1/payments/pay_2/transfers", line(1));
    assertEquals("{\"transfers\":[{\"recipient_id\":\"trcp_2\",\"amount\":30000}]}", server.request(1).body);
    assertNotNull(server.request(1).header("Idempotency-Key"));
    assertEquals("GET /v1/transfers/xfr_2", line(2));
    assertNull(server.request(2).header("Idempotency-Key"));
    assertEquals("GET /v1/transfers?payment_id=pay_1&recipient_id=trcp_1&status=processed&limit=1", line(3));
    assertEquals("GET /v1/transfers?payment_id=pay_1&recipient_id=trcp_1&status=processed&limit=1&starting_after=xfr_1", line(4));
    assertNull(server.request(4).header("Idempotency-Key"));
    assertEquals("POST /v1/transfers/xfr_1/hold", line(5));
    assertEquals("{\"hold_until\":\"2027-01-15T00:00:00.000Z\"}", server.request(5).body);
    assertEquals("hold-1", server.request(5).header("Idempotency-Key"));
    assertEquals("POST /v1/transfers/xfr_1/hold", line(6));
    assertEquals("{}", server.request(6).body);
    assertNotNull(server.request(6).header("Idempotency-Key"));
    assertEquals("POST /v1/transfers/xfr_1/release", line(7));
    assertEquals("{}", server.request(7).body);
    assertNotNull(server.request(7).header("Idempotency-Key"));
  }

  @Test
  void reversals() {
    server.json(201, REVERSAL)
        .json(201, REVERSAL_FAILED)
        .json(200, "{\"object\":\"list\",\"data\":[" + REVERSAL + "," + REVERSAL_FAILED + "],\"has_more\":false,\"next_cursor\":null}");
    TransferReversal r = client.transfers().reverse("xfr_1", map("amount", 20000),
        RequestOptions.builder().idempotencyKey("rev-1").build());
    assertEquals("xfrv_1", r.getId());
    assertEquals("transfer_reversal", r.getObject());
    assertEquals("xfr_1", r.getTransferId());
    assertEquals(20000L, r.getAmount());
    assertEquals("succeeded", r.getStatus());
    assertNull(r.getFailureMessage());
    assertTrue(r.isLivemode());
    assertEquals("2026-12-16T00:00:00.000Z", r.getCreatedAt());
    TransferReversal failed = client.transfers().reverse("xfr_1", null);
    assertEquals("failed", failed.getStatus());
    assertEquals("The recipient's balance is too low", failed.getFailureMessage());
    PagedList<TransferReversal> list = client.transfers().listReversals("xfr_1");
    assertEquals(2, list.getData().size());
    assertEquals("xfrv_2", list.getData().get(1).getId());
    assertNull(list.nextPage());

    assertEquals("POST /v1/transfers/xfr_1/reversals", line(0));
    assertEquals("{\"amount\":20000}", server.request(0).body);
    assertEquals("rev-1", server.request(0).header("Idempotency-Key"));
    assertEquals("POST /v1/transfers/xfr_1/reversals", line(1));
    assertEquals("{}", server.request(1).body);
    assertNotNull(server.request(1).header("Idempotency-Key"));
    assertEquals("GET /v1/transfers/xfr_1/reversals", line(2));
    assertNull(server.request(2).header("Idempotency-Key"));
  }

  @Test
  void events() {
    Event processed = event("transfer.processed", PROCESSED);
    assertEquals("transfer.processed", processed.getType());
    assertEquals("2026-12-15T00:01:00.000Z", processed.getDataObjectAsTransfer().getProcessedAt());
    Event failed = event("transfer.failed", FAILED);
    assertEquals("transfer.failed", failed.getType());
    assertEquals("provider_unconfirmed", failed.getDataObjectAsTransfer().getFailureCode());
    Event reversed = event("transfer.reversed", PROCESSED);
    assertEquals("transfer.reversed", reversed.getType());
    assertEquals(20000L, reversed.getDataObjectAsTransfer().getAmountReversed());
  }

  private static Event event(String type, String object) {
    long ts = 1764399600L;
    byte[] payload = ("{\"id\":\"evt_1\",\"object\":\"event\",\"type\":\"" + type + "\",\"data\":{\"object\":" + object + "}}")
        .getBytes(StandardCharsets.UTF_8);
    return Webhook.constructEvent(payload, Webhook.generateTestSignatureHeader(payload, "whsec_x", ts), Long.toString(ts), "whsec_x",
        300, Clock.fixed(Instant.ofEpochSecond(ts), ZoneOffset.UTC));
  }
}

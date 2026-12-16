package io.paymesh;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import io.paymesh.model.Event;
import io.paymesh.model.Payment;
import io.paymesh.model.VirtualAccount;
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

class VirtualAccountTest {
  private static final String OPEN =
      "{\"id\":\"vacc_1\",\"object\":\"virtual_account\",\"status\":\"active\",\"receivers\":[\"bank_account\"],"
        + "\"bank_account\":{\"account_number\":\"1112220061746877\",\"ifsc\":\"RATN0VAAPIS\"},\"currency\":\"INR\","
        + "\"connection_id\":\"conn_1\",\"provider\":\"sandbox\",\"expires_at\":null,\"payments_count\":2,\"amount_received\":50000,"
        + "\"metadata\":{},\"livemode\":false,\"created_at\":\"2026-12-14T00:00:00.000Z\",\"updated_at\":\"2026-12-14T00:00:00.000Z\"}";
  private static final String CLOSED =
      "{\"id\":\"vacc_2\",\"object\":\"virtual_account\",\"status\":\"closed\",\"receivers\":[\"bank_account\",\"vpa\"],"
        + "\"bank_account\":{\"account_number\":\"1112220061746877\",\"ifsc\":\"RATN0VAAPIS\",\"bank_name\":\"RBL Bank\","
        + "\"beneficiary_name\":\"Acme Traders\"},\"vpa\":\"rpy.payto00000468657501@icici\",\"currency\":\"INR\",\"name\":\"Acme Traders\","
        + "\"description\":\"Invoices\",\"reference\":\"ACME-2026\",\"customer_id\":\"cus_1\",\"connection_id\":\"conn_1\","
        + "\"provider\":\"razorpay\",\"expires_at\":\"2027-01-31T00:00:00.000Z\",\"close_reason\":\"idle\","
        + "\"closed_at\":\"2026-12-15T00:00:00.000Z\",\"payments_count\":3,\"amount_received\":2600000,\"metadata\":{\"region\":\"west\"},"
        + "\"livemode\":true,\"created_at\":\"2026-12-14T00:00:00.000Z\",\"updated_at\":\"2026-12-15T00:00:00.000Z\"}";
  private static final String FAILED =
      "{\"id\":\"vacc_3\",\"object\":\"virtual_account\",\"status\":\"failed\",\"receivers\":[\"vpa\"],\"currency\":\"INR\","
        + "\"connection_id\":\"conn_1\",\"expires_at\":null,\"failure_message\":\"Smart Collect is not enabled\",\"payments_count\":0,"
        + "\"amount_received\":0,\"metadata\":{},\"livemode\":false,\"created_at\":\"2026-12-14T00:00:00.000Z\","
        + "\"updated_at\":\"2026-12-14T00:00:00.000Z\"}";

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
  void virtualAccounts() {
    server.json(201, CLOSED)
        .json(201, OPEN)
        .json(200, FAILED)
        .json(200, "{\"object\":\"list\",\"data\":[" + OPEN + "],\"has_more\":true,\"next_cursor\":\"vacc_1\"}")
        .json(200, "{\"object\":\"list\",\"data\":[" + OPEN + "],\"has_more\":false,\"next_cursor\":\"vacc_1\"}")
        .json(200, CLOSED)
        .json(200, OPEN)
        .json(200, OPEN);
    VirtualAccount a = client.virtualAccounts().create(map("receivers", List.of("bank_account", "vpa"), "currency", "INR",
        "name", "Acme Traders", "description", "Invoices", "reference", "ACME-2026", "customer_id", "cus_1",
        "connection_id", "conn_1", "expires_at", "2027-01-31T00:00:00.000Z", "metadata", map("region", "west")),
        RequestOptions.builder().idempotencyKey("va-1").build());
    assertEquals("vacc_2", a.getId());
    assertEquals("virtual_account", a.getObject());
    assertEquals("closed", a.getStatus());
    assertEquals(List.of("bank_account", "vpa"), a.getReceivers());
    assertEquals("1112220061746877", a.getBankAccount().getAccountNumber());
    assertEquals("RATN0VAAPIS", a.getBankAccount().getIfsc());
    assertEquals("RBL Bank", a.getBankAccount().getBankName());
    assertEquals("Acme Traders", a.getBankAccount().getBeneficiaryName());
    assertEquals("rpy.payto00000468657501@icici", a.getVpa());
    assertEquals("INR", a.getCurrency());
    assertEquals("Acme Traders", a.getName());
    assertEquals("Invoices", a.getDescription());
    assertEquals("ACME-2026", a.getReference());
    assertEquals("cus_1", a.getCustomerId());
    assertEquals("conn_1", a.getConnectionId());
    assertEquals("razorpay", a.getProvider());
    assertEquals("2027-01-31T00:00:00.000Z", a.getExpiresAt());
    assertEquals("idle", a.getCloseReason());
    assertEquals("2026-12-15T00:00:00.000Z", a.getClosedAt());
    assertNull(a.getFailureMessage());
    assertEquals(3, a.getPaymentsCount());
    assertEquals(2600000L, a.getAmountReceived());
    assertEquals("west", a.getMetadata().get("region"));
    assertTrue(a.isLivemode());
    assertEquals("2026-12-14T00:00:00.000Z", a.getCreatedAt());
    assertEquals("2026-12-15T00:00:00.000Z", a.getUpdatedAt());

    VirtualAccount open = client.virtualAccounts().create(null);
    assertNull(open.getExpiresAt());
    assertNull(open.getVpa());
    assertNull(open.getBankAccount().getBankName());
    assertFalse(open.isLivemode());
    VirtualAccount failed = client.virtualAccounts().retrieve("vacc_3");
    assertEquals("failed", failed.getStatus());
    assertEquals("Smart Collect is not enabled", failed.getFailureMessage());
    assertNull(failed.getBankAccount());
    List<VirtualAccount> all = new ArrayList<>();
    client.virtualAccounts().list(map("status", "active", "customer_id", "cus_1", "reference", "ACME-2026", "limit", 1))
        .autoPagingIterable().forEach(all::add);
    assertEquals(2, all.size());
    assertEquals(2, all.get(0).getPaymentsCount());
    assertEquals(50000L, all.get(0).getAmountReceived());
    client.virtualAccounts().close("vacc_2");
    client.virtualAccounts().testTransfer("vacc_1", map("amount", 2500000, "mode", "RTGS"),
        RequestOptions.builder().idempotencyKey("credit-1").build());
    client.virtualAccounts().testTransfer("vacc_1", map("amount", 100));

    assertEquals("POST /v1/virtual_accounts", line(0));
    assertEquals("{\"receivers\":[\"bank_account\",\"vpa\"],\"currency\":\"INR\",\"name\":\"Acme Traders\",\"description\":\"Invoices\","
        + "\"reference\":\"ACME-2026\",\"customer_id\":\"cus_1\",\"connection_id\":\"conn_1\",\"expires_at\":\"2027-01-31T00:00:00.000Z\","
        + "\"metadata\":{\"region\":\"west\"}}", server.request(0).body);
    assertEquals("va-1", server.request(0).header("Idempotency-Key"));
    assertEquals("POST /v1/virtual_accounts", line(1));
    assertEquals("{}", server.request(1).body);
    assertTrue(server.request(1).header("Idempotency-Key") != null);
    assertEquals("GET /v1/virtual_accounts/vacc_3", line(2));
    assertNull(server.request(2).header("Idempotency-Key"));
    assertEquals("GET /v1/virtual_accounts?status=active&customer_id=cus_1&reference=ACME-2026&limit=1", line(3));
    assertEquals("GET /v1/virtual_accounts?status=active&customer_id=cus_1&reference=ACME-2026&limit=1&starting_after=vacc_1", line(4));
    assertNull(server.request(4).header("Idempotency-Key"));
    assertEquals("POST /v1/virtual_accounts/vacc_2/close", line(5));
    assertEquals("{}", server.request(5).body);
    assertTrue(server.request(5).header("Idempotency-Key") != null);
    assertEquals("POST /v1/virtual_accounts/vacc_1/test_transfer", line(6));
    assertEquals("{\"amount\":2500000,\"mode\":\"RTGS\"}", server.request(6).body);
    assertEquals("credit-1", server.request(6).header("Idempotency-Key"));
    assertEquals("POST /v1/virtual_accounts/vacc_1/test_transfer", line(7));
    assertEquals("{\"amount\":100}", server.request(7).body);
    assertTrue(server.request(7).header("Idempotency-Key") != null);
  }

  @Test
  void creditsOfAnAccount() {
    server.json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"pay_1\",\"object\":\"payment\",\"order_id\":\"ACME-2026/pay_x\","
        + "\"amount\":2500000,\"currency\":\"INR\",\"status\":\"succeeded\",\"virtual_account_id\":\"vacc_1\","
        + "\"payment_method\":{\"type\":\"bank_transfer\",\"details\":{\"bank_transfer\":{\"mode\":\"IMPS\",\"payer_account_last4\":\"1234\","
        + "\"payer_ifsc\":\"HDFC0000001\"},\"transfer_mode\":\"IMPS\",\"payer_account_last4\":\"1234\",\"payer_ifsc\":\"HDFC0000001\"}}}],"
        + "\"has_more\":false,\"next_cursor\":null}");
    Payment p = client.payments().list(map("virtual_account_id", "vacc_1")).getData().get(0);
    assertEquals("vacc_1", p.getVirtualAccountId());
    assertEquals("GET /v1/payments?virtual_account_id=vacc_1", line(0));
    assertEquals("bank_transfer", p.getPaymentMethod().getType());
    JsonNode details = p.getPaymentMethod().getDetails();
    assertEquals("IMPS", details.path("bank_transfer").path("mode").asText());
    assertEquals("1234", details.path("bank_transfer").path("payer_account_last4").asText());
    assertEquals("HDFC0000001", details.path("bank_transfer").path("payer_ifsc").asText());
    assertEquals("IMPS", details.path("transfer_mode").asText());
    assertEquals("1234", details.path("payer_account_last4").asText());
    assertEquals("HDFC0000001", details.path("payer_ifsc").asText());
  }

  @Test
  void events() {
    Event created = event("virtual_account.created", OPEN);
    assertEquals("virtual_account.created", created.getType());
    assertEquals("RATN0VAAPIS", created.getDataObjectAsVirtualAccount().getBankAccount().getIfsc());
    Event closed = event("virtual_account.closed", CLOSED);
    assertEquals("virtual_account.closed", closed.getType());
    assertEquals("idle", closed.getDataObjectAsVirtualAccount().getCloseReason());
  }

  private static Event event(String type, String object) {
    long ts = 1764399600L;
    byte[] payload = ("{\"id\":\"evt_1\",\"object\":\"event\",\"type\":\"" + type + "\",\"data\":{\"object\":" + object + "}}")
        .getBytes(StandardCharsets.UTF_8);
    return Webhook.constructEvent(payload, Webhook.generateTestSignatureHeader(payload, "whsec_x", ts), Long.toString(ts), "whsec_x",
        300, Clock.fixed(Instant.ofEpochSecond(ts), ZoneOffset.UTC));
  }
}

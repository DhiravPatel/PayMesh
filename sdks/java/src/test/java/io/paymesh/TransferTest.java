package io.paymesh;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.paymesh.model.CheckoutSession;
import io.paymesh.model.Event;
import io.paymesh.model.PaymentLink;
import io.paymesh.model.PaymentPage;
import io.paymesh.model.Refund;
import io.paymesh.model.RefundTransferReversal;
import io.paymesh.model.Subscription;
import io.paymesh.model.Transfer;
import io.paymesh.model.TransferEntry;
import io.paymesh.model.TransferPlan;
import io.paymesh.model.TransferPlanItem;
import io.paymesh.model.TransferRecipient;
import io.paymesh.model.TransferReversal;
import io.paymesh.model.TransferTotal;
import io.paymesh.param.CheckoutSessionCreateParams;
import io.paymesh.param.PaymentCreateParams;
import io.paymesh.param.RefundCreateParams;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.Arrays;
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

  private static final String PLAN =
      "{\"object\":\"transfer_plan\",\"payment_id\":\"pay_1\",\"status\":\"done\",\"transfers\":["
        + "{\"recipient_id\":\"trcp_1\",\"percent\":87.5,\"description\":\"Seller share\"},"
        + "{\"recipient_id\":\"trcp_2\",\"amount\":2000,\"on_hold\":true,\"hold_days\":7}],"
        + "\"transfer_ids\":[\"xfr_1\",\"xfr_2\"],\"livemode\":false,"
        + "\"created_at\":\"2026-12-15T00:00:00.000Z\",\"updated_at\":\"2026-12-15T00:01:00.000Z\"}";
  private static final String PLAN_FAILED =
      "{\"object\":\"transfer_plan\",\"payment_id\":\"pay_1\",\"status\":\"failed\",\"transfers\":["
        + "{\"recipient_id\":\"trcp_2\",\"percent\":12.5}],\"transfer_ids\":[],"
        + "\"failure_message\":\"The recipient trcp_2 is disabled\",\"livemode\":true,"
        + "\"created_at\":\"2026-12-15T00:00:00.000Z\",\"updated_at\":\"2026-12-15T00:01:00.000Z\"}";

  private static final String REFUND =
      "{\"id\":\"rfd_1\",\"object\":\"refund\",\"payment_id\":\"pay_1\",\"amount\":25000,\"currency\":\"INR\","
        + "\"status\":\"pending\",\"origin\":\"api\",\"metadata\":{},\"created_at\":\"2026-12-15T00:00:00.000Z\","
        + "\"updated_at\":\"2026-12-15T00:00:00.000Z\"}";
  private static final String REFUND_REVERSAL =
      "{\"object\":\"refund_transfer_reversal\",\"refund_id\":\"rfd_1\",\"payment_id\":\"pay_1\",\"status\":\"done\","
        + "\"reversal_ids\":[\"xfrv_1\",\"xfrv_2\"],\"livemode\":false,"
        + "\"created_at\":\"2026-12-15T00:00:00.000Z\",\"updated_at\":\"2026-12-15T00:01:00.000Z\"}";
  private static final String REFUND_REVERSAL_FAILED =
      "{\"object\":\"refund_transfer_reversal\",\"refund_id\":\"rfd_1\",\"payment_id\":\"pay_1\",\"status\":\"failed\","
        + "\"reversal_ids\":[\"xfrv_1\"],\"failure_message\":\"Insufficient balance at the recipient\",\"livemode\":true,"
        + "\"created_at\":\"2026-12-15T00:00:00.000Z\",\"updated_at\":\"2026-12-15T00:01:00.000Z\"}";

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

  @Test
  void splitPlans() {
    server.json(201, "{\"id\":\"pay_1\",\"object\":\"payment\",\"status\":\"requires_action\",\"amount\":100000,\"currency\":\"INR\"}")
        .json(201, "{\"id\":\"cs_1\",\"object\":\"checkout_session\",\"status\":\"open\",\"amount\":100000,\"currency\":\"INR\","
            + "\"order_id\":\"o\",\"url\":\"https://pay/cs_1\",\"livemode\":false,"
            + "\"transfers\":[{\"recipient_id\":\"trcp_1\",\"percent\":12.25}]}")
        .json(201, "{\"id\":\"plink_1\",\"object\":\"payment_link\",\"url\":\"https://pay/l/1\",\"amount\":50000,"
            + "\"currency\":\"INR\",\"livemode\":false,\"transfers\":[{\"recipient_id\":\"trcp_1\",\"percent\":87.5},"
            + "{\"recipient_id\":\"trcp_2\",\"amount\":2000,\"on_hold\":true,\"hold_days\":7}]}");
    List<TransferPlanItem> plan = List.of(TransferPlanItem.ofPercent("trcp_1", 87.5).description("Seller share"),
        TransferPlanItem.ofAmount("trcp_2", 2000).hold(7));
    client.payments().create(PaymentCreateParams.builder().amount(100000L).currency("INR").orderId("o").transfers(plan).build());
    CheckoutSession s = client.checkoutSessions().create(CheckoutSessionCreateParams.builder().amount(100000L).currency("INR")
        .orderId("o").returnUrl("https://m/r")
        .transfers(List.of(TransferPlanItem.ofPercent("trcp_1", 12.25), TransferPlanItem.ofAmount("trcp_2", 60000).hold()))
        .build());
    assertEquals(1, s.getTransfers().size());
    assertEquals("trcp_1", s.getTransfers().get(0).getRecipientId());
    assertEquals(12.25, s.getTransfers().get(0).getPercent());
    assertNull(s.getTransfers().get(0).getAmount());
    assertFalse(s.getTransfers().get(0).isOnHold());
    PaymentLink link = client.paymentLinks().create(map("amount", 50000, "currency", "INR", "description", "Handmade lamp",
        "transfers", List.of(TransferPlanItem.ofPercent("trcp_1", 87.5),
            map("recipient_id", "trcp_2", "amount", 2000, "on_hold", true, "hold_days", 7))));
    assertEquals(2, link.getTransfers().size());
    assertEquals(87.5, link.getTransfers().get(0).getPercent());
    assertEquals(2000L, link.getTransfers().get(1).getAmount());
    assertTrue(link.getTransfers().get(1).isOnHold());
    assertEquals(7, link.getTransfers().get(1).getHoldDays());

    assertEquals("POST /v1/payments", line(0));
    assertEquals("{\"amount\":100000,\"currency\":\"INR\",\"order_id\":\"o\",\"transfers\":["
        + "{\"recipient_id\":\"trcp_1\",\"percent\":87.5,\"description\":\"Seller share\"},"
        + "{\"recipient_id\":\"trcp_2\",\"amount\":2000,\"on_hold\":true,\"hold_days\":7}]}", server.request(0).body);
    assertEquals("POST /v1/checkout/sessions", line(1));
    assertEquals("{\"amount\":100000,\"currency\":\"INR\",\"order_id\":\"o\",\"return_url\":\"https://m/r\",\"transfers\":["
        + "{\"recipient_id\":\"trcp_1\",\"percent\":12.25},{\"recipient_id\":\"trcp_2\",\"amount\":60000,\"on_hold\":true}]}",
        server.request(1).body);
    assertEquals("POST /v1/payment_links", line(2));
    assertEquals("{\"amount\":50000,\"currency\":\"INR\",\"description\":\"Handmade lamp\",\"transfers\":["
        + "{\"recipient_id\":\"trcp_1\",\"percent\":87.5},"
        + "{\"recipient_id\":\"trcp_2\",\"amount\":2000,\"on_hold\":true,\"hold_days\":7}]}", server.request(2).body);
  }

  @Test
  void retrievePlan() {
    server.json(200, PLAN).json(200, PLAN_FAILED);
    TransferPlan p = client.transfers().retrievePlan("pay_1");
    assertEquals("transfer_plan", p.getObject());
    assertEquals("pay_1", p.getPaymentId());
    assertEquals("done", p.getStatus());
    assertEquals(List.of("xfr_1", "xfr_2"), p.getTransferIds());
    assertNull(p.getFailureMessage());
    assertFalse(p.isLivemode());
    assertEquals("2026-12-15T00:00:00.000Z", p.getCreatedAt());
    assertEquals("2026-12-15T00:01:00.000Z", p.getUpdatedAt());
    assertEquals("req_hdr", p.getLastResponse().getRequestId());
    TransferPlanItem first = p.getTransfers().get(0);
    assertEquals("trcp_1", first.getRecipientId());
    assertNull(first.getAmount());
    assertEquals(87.5, first.getPercent());
    assertNull(first.getOnHold());
    assertNull(first.getHoldDays());
    assertEquals("Seller share", first.getDescription());
    TransferPlanItem second = p.getTransfers().get(1);
    assertEquals(2000L, second.getAmount());
    assertNull(second.getPercent());
    assertTrue(second.isOnHold());
    assertEquals(7, second.getHoldDays());
    assertNull(second.getDescription());

    TransferPlan failed = client.transfers().retrievePlan("pay_1", RequestOptions.NONE);
    assertEquals("failed", failed.getStatus());
    assertTrue(failed.getTransferIds().isEmpty());
    assertEquals("The recipient trcp_2 is disabled", failed.getFailureMessage());
    assertTrue(failed.isLivemode());
    assertEquals(12.5, failed.getTransfers().get(0).getPercent());

    assertEquals("GET /v1/payments/pay_1/transfer_plan", line(0));
    assertNull(server.request(0).header("Idempotency-Key"));
    assertEquals("GET /v1/payments/pay_1/transfer_plan", line(1));
  }

  @Test
  void planFailedEvent() {
    Event ev = event("transfer_plan.failed", PLAN_FAILED);
    assertEquals("transfer_plan.failed", ev.getType());
    TransferPlan p = ev.getDataObjectAsTransferPlan();
    assertEquals("failed", p.getStatus());
    assertEquals("pay_1", p.getPaymentId());
    assertEquals("The recipient trcp_2 is disabled", p.getFailureMessage());
    assertEquals(12.5, p.getTransfers().get(0).getPercent());
    assertNotNull(p.getRawJson());
  }

  @Test
  void refundsThatReverseTransfers() {
    server.json(201, REFUND).json(201, REFUND)
        .json(200, REFUND_REVERSAL).json(200, REFUND_REVERSAL_FAILED)
        .json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"xfrv_1\",\"object\":\"transfer_reversal\",\"transfer_id\":\"xfr_1\","
            + "\"amount\":15000,\"status\":\"succeeded\",\"refund_id\":\"rfd_1\",\"livemode\":false,"
            + "\"created_at\":\"2026-12-15T00:01:00.000Z\"}],\"has_more\":false,\"next_cursor\":null}");
    Refund refund = client.refunds().create(RefundCreateParams.builder().paymentId("pay_1").amount(25000L).reverseTransfers(true).build());
    assertEquals("rfd_1", refund.getId());
    client.payments().createRefund("pay_1", RefundCreateParams.builder().amount(25000L).reverseTransfers(true).build());

    RefundTransferReversal r = client.refunds().transferReversal("rfd_1");
    assertEquals("refund_transfer_reversal", r.getObject());
    assertEquals("rfd_1", r.getRefundId());
    assertEquals("pay_1", r.getPaymentId());
    assertEquals("done", r.getStatus());
    assertEquals(List.of("xfrv_1", "xfrv_2"), r.getReversalIds());
    assertNull(r.getFailureMessage());
    assertFalse(r.isLivemode());
    assertEquals("2026-12-15T00:00:00.000Z", r.getCreatedAt());
    assertEquals("2026-12-15T00:01:00.000Z", r.getUpdatedAt());
    assertEquals("req_hdr", r.getLastResponse().getRequestId());
    RefundTransferReversal failed = client.refunds().transferReversal("rfd_1", RequestOptions.NONE);
    assertEquals("failed", failed.getStatus());
    assertEquals(List.of("xfrv_1"), failed.getReversalIds());
    assertEquals("Insufficient balance at the recipient", failed.getFailureMessage());
    assertTrue(failed.isLivemode());
    PagedList<TransferReversal> list = client.transfers().listReversals("xfr_1");
    assertEquals("rfd_1", list.getData().get(0).getRefundId());

    assertEquals("POST /v1/refunds", line(0));
    assertEquals("{\"payment_id\":\"pay_1\",\"amount\":25000,\"reverse_transfers\":true}", server.request(0).body);
    assertEquals("POST /v1/payments/pay_1/refunds", line(1));
    assertEquals("{\"amount\":25000,\"reverse_transfers\":true}", server.request(1).body);
    assertEquals("GET /v1/refunds/rfd_1/transfer_reversal", line(2));
    assertNull(server.request(2).header("Idempotency-Key"));
    assertEquals("GET /v1/refunds/rfd_1/transfer_reversal", line(3));
    assertEquals("GET /v1/transfers/xfr_1/reversals", line(4));
  }

  @Test
  void statements() {
    String entry =
        "{\"id\":\"xfe_1\",\"object\":\"transfer_entry\",\"type\":\"reversal\",\"recipient_id\":\"trcp_1\","
        + "\"transfer_id\":\"xfr_1\",\"payment_id\":\"pay_1\",\"order_id\":\"ORDER-1\",\"reversal_id\":\"xfrv_1\","
        + "\"refund_id\":\"rfd_1\",\"amount\":-15000,\"currency\":\"INR\",\"description\":\"Lamp\","
        + "\"livemode\":false,\"created_at\":\"2026-12-14T00:01:00.000Z\"}";
    String total =
        "{\"id\":\"trcp_1:INR\",\"object\":\"transfer_total\",\"recipient_id\":\"trcp_1\","
        + "\"recipient_name\":\"Seller A\",\"recipient_reference\":\"seller-a\",\"currency\":\"INR\","
        + "\"transferred\":60000,\"transfer_count\":2,\"reversed\":15000,\"reversal_count\":1,\"net\":45000,"
        + "\"livemode\":false}";
    server.json(200, "{\"object\":\"list\",\"data\":[" + entry + "],\"has_more\":false,\"next_cursor\":null}")
        .json(200, "{\"object\":\"list\",\"data\":[" + total + "],\"has_more\":false,\"next_cursor\":null}");
    TransferEntry e = client.transfers().listEntries(Map.of("recipient_id", "trcp_1")).getData().get(0);
    assertEquals("reversal", e.getType());
    assertEquals(-15000, e.getAmount());
    assertEquals("xfrv_1", e.getReversalId());
    assertEquals("rfd_1", e.getRefundId());
    assertEquals("ORDER-1", e.getOrderId());
    TransferTotal t = client.transfers().listTotals(Map.of("group_by", "recipient")).getData().get(0);
    assertEquals(45000, t.getNet());
    assertEquals(2, t.getTransferCount());
    assertEquals("seller-a", t.getRecipientReference());
    assertEquals("GET /v1/transfer_entries?recipient_id=trcp_1", line(0));
    assertEquals("GET /v1/transfer_totals?group_by=recipient", line(1));
  }

  @Test
  void refundTransferReversalFailedEvent() {
    Event ev = event("refund_transfer_reversal.failed", REFUND_REVERSAL_FAILED);
    assertEquals("refund_transfer_reversal.failed", ev.getType());
    RefundTransferReversal r = ev.getDataObjectAsRefundTransferReversal();
    assertEquals("failed", r.getStatus());
    assertEquals("rfd_1", r.getRefundId());
    assertEquals("pay_1", r.getPaymentId());
    assertEquals(List.of("xfrv_1"), r.getReversalIds());
    assertEquals("Insufficient balance at the recipient", r.getFailureMessage());
    assertNotNull(r.getRawJson());
  }

  private static Event event(String type, String object) {
    long ts = 1764399600L;
    byte[] payload = ("{\"id\":\"evt_1\",\"object\":\"event\",\"type\":\"" + type + "\",\"data\":{\"object\":" + object + "}}")
        .getBytes(StandardCharsets.UTF_8);
    return Webhook.constructEvent(payload, Webhook.generateTestSignatureHeader(payload, "whsec_x", ts), Long.toString(ts), "whsec_x",
        300, Clock.fixed(Instant.ofEpochSecond(ts), ZoneOffset.UTC));
  }

  @Test
  void recurringAndPageSplitPlans() {
    String split = "\"transfers\":[{\"recipient_id\":\"trcp_1\",\"percent\":87.5}]";
    server.enqueue(201, "{\"id\":\"sub_1\",\"object\":\"subscription\"," + split + "}");
    server.enqueue(200, "{\"id\":\"sub_1\",\"object\":\"subscription\"}");
    server.enqueue(201, "{\"id\":\"pay_1\",\"object\":\"payment\"}");
    server.enqueue(201, "{\"id\":\"ppage_1\",\"object\":\"payment_page\"," + split + "}");
    server.enqueue(200, "{\"id\":\"ppage_1\",\"object\":\"payment_page\"}");
    Object plan = Arrays.asList(TransferPlanItem.ofPercent("trcp_1", 87.5));
    Subscription sub = client.subscriptions().create(map("customer_id", "cus_1", "plan_id", "plan_1", "transfers", plan));
    assertEquals(87.5, sub.getTransfers().get(0).getPercent());
    assertNull(client.subscriptions().update("sub_1", map("transfers", null)).getTransfers());
    client.mandates().createExecution(
        "mdt_1", map("amount", 50000, "order_id", "o", "transfers", Arrays.asList(TransferPlanItem.ofAmount("trcp_1", 2000))));
    PaymentPage page = client.paymentPages().create(map("title", "T", "transfers", plan));
    assertEquals("trcp_1", page.getTransfers().get(0).getRecipientId());
    assertNull(client.paymentPages().update("ppage_1", map("transfers", null)).getTransfers());

    assertEquals("{\"customer_id\":\"cus_1\",\"plan_id\":\"plan_1\"," + split + "}", server.request(0).body);
    assertEquals("{\"transfers\":null}", server.request(1).body);
    assertEquals("POST /v1/mandates/mdt_1/executions", line(2));
    assertEquals(
        "{\"amount\":50000,\"order_id\":\"o\",\"transfers\":[{\"recipient_id\":\"trcp_1\",\"amount\":2000}]}", server.request(2).body);
    assertEquals("{\"title\":\"T\"," + split + "}", server.request(3).body);
    assertEquals("{\"transfers\":null}", server.request(4).body);
  }

  @Test
  void splitPlansOfLinksItemsAndBatchRefunds() {
    String split = "\"transfers\":[{\"recipient_id\":\"trcp_1\",\"percent\":87.5}]";
    server.enqueue(200, "{\"id\":\"plink_1\",\"object\":\"payment_link\"}");
    server.enqueue(200, "{\"id\":\"ppage_1\",\"object\":\"payment_page\",\"items\":[{\"id\":\"ppi_1\"," + split + "},{\"id\":\"ppi_2\"}]}");
    server.enqueue(201, "{\"id\":\"batch_1\",\"object\":\"batch\"}");
    assertNull(client.paymentLinks().update("plink_1", map("transfers", null)).getTransfers());
    PaymentPage page = client.paymentPages().update("ppage_1", map("items", Arrays.asList(
        map("id", "ppi_1", "name", "Pot", "amount", 100, "transfers", Arrays.asList(TransferPlanItem.ofPercent("trcp_1", 87.5))), map("id", "ppi_2", "transfers", null))));
    assertEquals(87.5, page.getItems().get(0).getTransfers().get(0).getPercent());
    assertNull(page.getItems().get(1).getTransfers());
    client.batches().create(map("type", "refunds", "rows", Arrays.asList(map("payment_id", "pay_1", "reverse_transfers", true))));

    assertEquals("{\"transfers\":null}", server.request(0).body);
    assertEquals("{\"items\":[{\"id\":\"ppi_1\",\"name\":\"Pot\",\"amount\":100," + split + "},{\"id\":\"ppi_2\",\"transfers\":null}]}", server.request(1).body);
    assertEquals("{\"type\":\"refunds\",\"rows\":[{\"payment_id\":\"pay_1\",\"reverse_transfers\":true}]}", server.request(2).body);
  }
}

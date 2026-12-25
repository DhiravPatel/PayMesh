package io.paymesh;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.paymesh.exception.InvalidRequestException;
import io.paymesh.model.Batch;
import io.paymesh.model.BatchRow;
import io.paymesh.model.CheckoutSession;
import io.paymesh.model.Coupon;
import io.paymesh.model.Event;
import io.paymesh.model.PaymentLinkAmountType;
import io.paymesh.model.PaymentPage;
import io.paymesh.model.PaymentPageOrder;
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

class PaymentPageAndBatchTest {
  private static final String PAGE =
      "{\"id\":\"ppg_1\",\"object\":\"payment_page\",\"url\":\"https://pay.example/page/fair\",\"slug\":\"fair\",\"status\":\"active\",\"title\":\"Fair\","
        + "\"description\":\"\",\"currency\":\"INR\",\"items\":[{\"id\":\"ppi_1\",\"name\":\"Ticket\",\"amount_type\":\"fixed\",\"amount\":50000,\"required\":true,"
        + "\"max_quantity\":5,\"stock\":100,\"sold\":7},{\"id\":\"ppi_2\",\"name\":\"Donation\",\"amount_type\":\"customer_choice\",\"amount\":10000,"
        + "\"min_amount\":1000,\"required\":false,\"max_quantity\":1,\"stock\":null,\"sold\":0}],\"customer_fields\":{\"name\":\"required\","
        + "\"email\":\"required\",\"phone\":\"off\"},\"fields\":[{\"key\":\"size\",\"label\":\"Size\",\"type\":\"select\",\"required\":true,\"options\":[\"S\",\"M\"]}],"
        + "\"theme_color\":\"#112233\",\"metadata\":{\"event\":\"fair\"},\"expires_at\":null,\"orders_paid\":7,\"amount_paid\":350000,\"qr_code\":\"<svg/>\","
        + "\"livemode\":false,\"created_at\":\"2026-12-10T00:00:00.000Z\",\"updated_at\":\"2026-12-11T00:00:00.000Z\"}";
  private static final String BATCH =
      "{\"id\":\"bat_1\",\"object\":\"batch\",\"type\":\"refunds\",\"name\":\"December\",\"status\":\"running\",\"total\":3,\"pending\":1,\"created\":1,"
        + "\"failed\":1,\"skipped\":0,\"wait_until\":\"2026-12-10T01:00:00.000Z\",\"wait_reason\":\"e-mail limit\",\"livemode\":false,"
        + "\"created_at\":\"2026-12-10T00:00:00.000Z\",\"completed_at\":null}";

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

  private static String order(String id) {
    return "{\"id\":\"" + id + "\",\"object\":\"payment_page_order\",\"payment_page_id\":\"ppg_1\",\"checkout_session_id\":\"cs_1\",\"payment_id\":\"pay_1\","
        + "\"status\":\"paid\",\"amount\":100000,\"currency\":\"INR\",\"lines\":[{\"item_id\":\"ppi_1\",\"name\":\"Ticket\",\"unit_amount\":50000,\"quantity\":2,"
        + "\"amount\":100000}],\"customer\":{\"name\":\"Asha\",\"email\":\"asha@example.com\"},\"answers\":[{\"key\":\"size\",\"label\":\"Size\",\"value\":\"M\"}],"
        + "\"paid_at\":\"2026-12-10T00:05:00.000Z\",\"livemode\":false,\"created_at\":\"2026-12-10T00:00:00.000Z\"}";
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
  void paymentPages() {
    server.json(201, PAGE)
        .json(200, PAGE)
        .json(200, "{\"object\":\"list\",\"data\":[" + PAGE + "],\"has_more\":true,\"next_cursor\":\"ppg_2\"}")
        .json(200, "{\"object\":\"list\",\"data\":[" + PAGE + "],\"has_more\":false,\"next_cursor\":\"ppg_1\"}")
        .json(200, PAGE)
        .json(200, PAGE);
    Map<String, Object> create = map("title", "Fair", "currency", "INR",
        "items", Arrays.asList(map("name", "Ticket", "amount", 50000, "max_quantity", 5, "stock", 0)),
        "customer_fields", map("email", "required"),
        "fields", Arrays.asList(map("key", "size", "label", "Size", "type", "select", "options", Arrays.asList("S", "M"))));
    PaymentPage p = client.paymentPages().create(create);
    assertEquals("ppg_1", p.getId());
    assertEquals("https://pay.example/page/fair", p.getUrl());
    assertEquals("active", p.getStatus());
    assertEquals(2, p.getItems().size());
    assertEquals(50000L, p.getItems().get(0).getAmount());
    assertTrue(p.getItems().get(0).isRequired());
    assertEquals(5, p.getItems().get(0).getMaxQuantity());
    assertEquals(100L, p.getItems().get(0).getStock());
    assertEquals(7L, p.getItems().get(0).getSold());
    assertEquals(PaymentLinkAmountType.CUSTOMER_CHOICE, p.getItems().get(1).getAmountType());
    assertEquals(1000L, p.getItems().get(1).getMinAmount());
    assertNull(p.getItems().get(1).getMaxAmount());
    assertNull(p.getItems().get(1).getStock());
    assertEquals("off", p.getCustomerFields().getPhone());
    assertEquals(Arrays.asList("S", "M"), p.getFields().get(0).getOptions());
    assertEquals("#112233", p.getThemeColor());
    assertEquals("fair", p.getMetadata().get("event"));
    assertNull(p.getExpiresAt());
    assertNull(p.getButtonText());
    assertEquals(7L, p.getOrdersPaid());
    assertEquals(350000L, p.getAmountPaid());

    assertEquals("<svg/>", client.paymentPages().retrieve("ppg_1", RequestOptions.builder().expand("qr_code").build()).getQrCode());
    int n = 0;
    for (PaymentPage each : client.paymentPages().list(map("status", "active")).autoPagingIterable()) {
      assertEquals("ppg_1", each.getId());
      n++;
    }
    assertEquals(2, n);
    client.paymentPages().activate("ppg_1");
    client.paymentPages().deactivate("ppg_1", RequestOptions.builder().idempotencyKey("off-1").build());

    assertEquals("POST /v1/payment_pages", line(0));
    assertEquals("{\"title\":\"Fair\",\"currency\":\"INR\",\"items\":[{\"name\":\"Ticket\",\"amount\":50000,\"max_quantity\":5,\"stock\":0}],"
        + "\"customer_fields\":{\"email\":\"required\"},\"fields\":[{\"key\":\"size\",\"label\":\"Size\",\"type\":\"select\",\"options\":[\"S\",\"M\"]}]}", server.request(0).body);
    assertEquals("GET /v1/payment_pages/ppg_1?expand%5B%5D=qr_code", line(1));
    assertNull(server.request(1).header("Idempotency-Key"));
    assertEquals("GET /v1/payment_pages?status=active", line(2));
    assertEquals("GET /v1/payment_pages?status=active&starting_after=ppg_2", line(3));
    assertEquals("POST /v1/payment_pages/ppg_1/activate", line(4));
    assertEquals("{}", server.request(4).body);
    assertTrue(server.request(4).header("Idempotency-Key") != null);
    assertEquals("POST /v1/payment_pages/ppg_1/deactivate", line(5));
    assertEquals("off-1", server.request(5).header("Idempotency-Key"));
  }

  @Test
  void paymentPageUpdateSendsNullEmptyListsAndEmptyTexts() {
    server.json(200, PAGE).json(200, PAGE).json(200, PAGE);
    client.paymentPages().update("ppg_1", map("title", "Winter fair"));
    Map<String, Object> change = map(
        // A null stock is left out, which is the same: no limit.
        "items", Arrays.asList(map("id", "ppi_1", "name", "Ticket", "amount", 60000, "stock", null), map("name", "Poster", "amount", 100)),
        "fields", Arrays.asList(), "allowed_methods", Arrays.asList(), "metadata", map(),
        "description", "", "button_text", "", "success_message", "", "theme_color", "", "return_url", "", "expires_at", null);
    client.paymentPages().update("ppg_1", change);
    assertTrue(change.containsKey("expires_at") && change.get("expires_at") == null); // caller's map unchanged
    client.paymentPages().update("ppg_1", map("expires_at", "2027-01-01T00:00:00.000Z"));

    assertEquals("PATCH /v1/payment_pages/ppg_1", line(0));
    assertEquals("{\"title\":\"Winter fair\"}", server.request(0).body);
    assertTrue(server.request(0).header("Idempotency-Key") != null);
    assertEquals("{\"items\":[{\"id\":\"ppi_1\",\"name\":\"Ticket\",\"amount\":60000},{\"name\":\"Poster\",\"amount\":100}],\"fields\":[],"
        + "\"allowed_methods\":[],\"metadata\":{},\"description\":\"\",\"button_text\":\"\",\"success_message\":\"\",\"theme_color\":\"\","
        + "\"return_url\":\"\",\"expires_at\":null}", server.request(1).body);
    assertEquals("{\"expires_at\":\"2027-01-01T00:00:00.000Z\"}", server.request(2).body);
  }

  @Test
  void paymentPageOrders() {
    server.json(200, "{\"object\":\"list\",\"data\":[" + order("ppo_2") + "],\"has_more\":true,\"next_cursor\":\"ppo_2\"}")
        .json(200, "{\"object\":\"list\",\"data\":[" + order("ppo_1") + "],\"has_more\":false,\"next_cursor\":\"ppo_1\"}")
        .json(200, order("ppo_1"))
        .json(200, "{\"id\":\"ppo_3\",\"object\":\"payment_page_order\",\"status\":\"open\",\"paid_at\":null}");
    RequestOptions pii = RequestOptions.builder().expand("customer_pii").build();
    List<PaymentPageOrder> orders = new ArrayList<>();
    client.paymentPageOrders()
        .list(map("payment_page_id", "ppg_1", "payment_id", "pay_1", "status", "paid",
            "created", map("gte", "2026-12-01T00:00:00.000Z", "lt", "2026-12-11T00:00:00.000Z")), pii)
        .autoPagingIterable().forEach(orders::add);
    assertEquals(2, orders.size());
    PaymentPageOrder o = orders.get(1);
    assertEquals("ppo_1", o.getId());
    assertEquals("ppg_1", o.getPaymentPageId());
    assertEquals("cs_1", o.getCheckoutSessionId());
    assertEquals("pay_1", o.getPaymentId());
    assertEquals(100000L, o.getAmount());
    assertEquals("ppi_1", o.getLines().get(0).getItemId());
    assertEquals(50000L, o.getLines().get(0).getUnitAmount());
    assertEquals(2, o.getLines().get(0).getQuantity());
    assertEquals("asha@example.com", o.getCustomer().getEmail());
    assertEquals("M", o.getAnswers().get(0).getValue());
    client.paymentPageOrders().retrieve("ppo_1", pii);
    PaymentPageOrder open = client.paymentPageOrders().retrieve("ppo_3");
    assertEquals("open", open.getStatus());
    assertNull(open.getPaidAt());
    assertNull(open.getCustomer());
    assertNull(open.getAnswers());

    String filters = "payment_page_id=ppg_1&payment_id=pay_1&status=paid&created%5Bgte%5D=2026-12-01T00%3A00%3A00.000Z&created%5Blt%5D=2026-12-11T00%3A00%3A00.000Z";
    assertEquals("GET /v1/payment_page_orders?" + filters + "&expand%5B%5D=customer_pii", line(0));
    assertEquals("GET /v1/payment_page_orders?" + filters + "&starting_after=ppo_2&expand%5B%5D=customer_pii", line(1));
    assertEquals("GET /v1/payment_page_orders/ppo_1?expand%5B%5D=customer_pii", line(2));
    assertEquals("GET /v1/payment_page_orders/ppo_3", line(3));
  }

  @Test
  void paymentPageOrderRestock() {
    String back = "{\"id\":\"ppo_1\",\"object\":\"payment_page_order\",\"status\":\"paid\",\"lines\":[{\"item_id\":\"ppi_1\","
        + "\"name\":\"Ticket\",\"unit_amount\":50000,\"quantity\":2,\"amount\":100000,\"restocked\":1}]}";
    server.json(200, back).json(200, back);
    PaymentPageOrder o = client.paymentPageOrders().restock("ppo_1", map("lines", List.of(map("item_id", "ppi_1", "quantity", 1))));
    assertEquals(1, o.getLines().get(0).getRestocked());
    client.paymentPageOrders().restock("ppo_1", null);
    assertEquals("POST /v1/payment_page_orders/ppo_1/restock", line(0));
    assertEquals("{\"lines\":[{\"item_id\":\"ppi_1\",\"quantity\":1}]}", server.request(0).body);
    assertEquals("{}", server.request(1).body);
  }

  @Test
  void discountCodes() {
    String coupon = "{\"id\":\"cpn_1\",\"object\":\"coupon\",\"code\":\"FAIR10\",\"name\":\"Fair\",\"percent_off\":1000,\"duration\":\"once\","
        + "\"times_redeemed\":0,\"active\":true,\"applies_to\":[\"subscriptions\",\"payment_pages\"],\"metadata\":{},\"livemode\":false,"
        + "\"created_at\":\"2026-12-01T00:00:00.000Z\"}";
    String withCoupons = PAGE.substring(0, PAGE.length() - 1) + ",\"allow_coupons\":true}";
    server.json(201, coupon).json(200, coupon).json(201, withCoupons).json(200, PAGE).json(200, PAGE).json(200, discounted());
    Coupon c = client.coupons().create(map("code", "fair10", "name", "Fair", "percent_off", 1000, "duration", "once",
        "applies_to", Arrays.asList("subscriptions", "payment_pages")));
    assertEquals(Arrays.asList("subscriptions", "payment_pages"), c.getAppliesTo());
    client.coupons().update("cpn_1", map("applies_to", Arrays.asList("payment_pages")));
    PaymentPage p = client.paymentPages().create(map("title", "Fair", "currency", "INR",
        "items", Arrays.asList(map("name", "Ticket", "amount", 50000)), "allow_coupons", true));
    assertTrue(p.isAllowCoupons());
    assertFalse(client.paymentPages().update("ppg_1", map("allow_coupons", false)).isAllowCoupons());
    client.paymentPages().update("ppg_1", map("title", "Fair"));
    PaymentPageOrder o = client.paymentPageOrders().retrieve("ppo_1");
    assertEquals("cpn_1", o.getDiscount().getCouponId());
    assertEquals("FAIR10", o.getDiscount().getCode());
    assertEquals(10000L, o.getDiscount().getAmount());
    assertEquals(o.getLines().get(0).getAmount(), o.getAmount() + o.getDiscount().getAmount());

    assertEquals("POST /v1/coupons", line(0));
    assertEquals("{\"code\":\"fair10\",\"name\":\"Fair\",\"percent_off\":1000,\"duration\":\"once\","
        + "\"applies_to\":[\"subscriptions\",\"payment_pages\"]}", server.request(0).body);
    assertEquals("PATCH /v1/coupons/cpn_1", line(1));
    assertEquals("{\"applies_to\":[\"payment_pages\"]}", server.request(1).body);
    assertEquals("POST /v1/payment_pages", line(2));
    assertEquals("{\"title\":\"Fair\",\"currency\":\"INR\",\"items\":[{\"name\":\"Ticket\",\"amount\":50000}],\"allow_coupons\":true}",
        server.request(2).body);
    assertEquals("PATCH /v1/payment_pages/ppg_1", line(3));
    assertEquals("{\"allow_coupons\":false}", server.request(3).body);
    assertEquals("{\"title\":\"Fair\"}", server.request(4).body);
    assertEquals("GET /v1/payment_page_orders/ppo_1", line(5));

    PaymentPageOrder paid = event("payment_page_order.paid", discounted()).getDataObjectAsPaymentPageOrder();
    assertEquals("FAIR10", paid.getDiscount().getCode());
    assertEquals(90000L, paid.getAmount());
    assertNull(event("payment_page_order.paid", order("ppo_2")).getDataObjectAsPaymentPageOrder().getDiscount());
  }

  private static String discounted() {
    return "{\"id\":\"ppo_1\",\"object\":\"payment_page_order\",\"payment_page_id\":\"ppg_1\",\"checkout_session_id\":\"cs_1\",\"status\":\"paid\","
        + "\"amount\":90000,\"currency\":\"INR\",\"lines\":[{\"item_id\":\"ppi_1\",\"name\":\"Ticket\",\"unit_amount\":50000,\"quantity\":2,"
        + "\"amount\":100000}],\"discount\":{\"coupon_id\":\"cpn_1\",\"code\":\"FAIR10\",\"amount\":10000},\"livemode\":false,"
        + "\"created_at\":\"2026-12-10T00:00:00.000Z\"}";
  }

  @Test
  void batches() {
    server.json(201, BATCH)
        .json(201, BATCH)
        .json(200, BATCH)
        .json(200, "{\"object\":\"list\",\"data\":[" + BATCH + "],\"has_more\":false,\"next_cursor\":\"bat_1\"}")
        .json(200, "{\"object\":\"list\",\"data\":[" + "{\"id\":\"batr_1\",\"object\":\"batch_row\",\"row_number\":1,\"status\":\"created\",\"object_id\":\"rfd_1\",\"amount\":100,\"payment_id\":\"pay_1\"}" + "],\"has_more\":true,\"next_cursor\":\"batr_1\"}")
        .json(200, "{\"object\":\"list\",\"data\":[" + "{\"id\":\"batr_2\",\"object\":\"batch_row\",\"row_number\":2,\"status\":\"failed\",\"payment_id\":\"pay_2\",\"error\":{\"code\":\"refund_amount_exceeds\",\"param\":\"amount\",\"message\":\"too much\"}}" + "],\"has_more\":false,\"next_cursor\":\"batr_2\"}")
        .json(200, "{\"object\":\"list\",\"data\":[],\"has_more\":false,\"next_cursor\":null}")
        .json(200, BATCH);
    Batch b = client.batches().create(map("type", "payment_links", "name", "December",
        "rows", Arrays.asList(map("amount", 100, "currency", "INR", "reference", "INV-1"))));
    assertEquals("bat_1", b.getId());
    assertEquals("running", b.getStatus());
    assertEquals(3, b.getTotal());
    assertEquals(1, b.getPending());
    assertEquals(1, b.getCreated());
    assertEquals(1, b.getFailed());
    assertEquals("2026-12-10T01:00:00.000Z", b.getWaitUntil());
    assertEquals("2026-12-10T00:00:00.000Z", b.getCreatedAt());
    assertNull(b.getCompletedAt());
    client.batches().create(map("type", "refunds", "rows", Arrays.asList(map("payment_id", "pay_1"),
        map("order_id", "order_2", "amount", 500, "refund_reference", "R-2"))), RequestOptions.builder().idempotencyKey("refunds-1").build());
    client.batches().retrieve("bat_1");
    assertEquals("refunds", client.batches().list(map("type", "refunds", "status", "running")).getData().get(0).getType());
    List<BatchRow> rows = new ArrayList<>();
    client.batches().listRows("bat_1", null).autoPagingIterable().forEach(rows::add);
    assertEquals(2, rows.size());
    assertEquals(1, rows.get(0).getRowNumber());
    assertEquals("rfd_1", rows.get(0).getObjectId());
    assertEquals(100L, rows.get(0).getAmount());
    assertNull(rows.get(0).getError());
    assertEquals("failed", rows.get(1).getStatus());
    assertEquals("refund_amount_exceeds", rows.get(1).getError().getCode());
    assertEquals("amount", rows.get(1).getError().getParam());
    assertNull(rows.get(1).getAmount());
    client.batches().listRows("bat_1", map("status", "failed", "limit", 100));
    client.batches().cancel("bat_1");

    assertEquals("POST /v1/batches", line(0));
    assertEquals("{\"type\":\"payment_links\",\"name\":\"December\",\"rows\":[{\"amount\":100,\"currency\":\"INR\",\"reference\":\"INV-1\"}]}", server.request(0).body);
    assertTrue(server.request(0).header("Idempotency-Key") != null);
    assertEquals("{\"type\":\"refunds\",\"rows\":[{\"payment_id\":\"pay_1\"},{\"order_id\":\"order_2\",\"amount\":500,\"refund_reference\":\"R-2\"}]}", server.request(1).body);
    assertEquals("refunds-1", server.request(1).header("Idempotency-Key"));
    assertEquals("GET /v1/batches/bat_1", line(2));
    assertEquals("GET /v1/batches?type=refunds&status=running", line(3));
    assertEquals("GET /v1/batches/bat_1/rows", line(4));
    assertEquals("GET /v1/batches/bat_1/rows?starting_after=batr_1", line(5));
    assertEquals("GET /v1/batches/bat_1/rows?status=failed&limit=100", line(6));
    assertEquals("POST /v1/batches/bat_1/cancel", line(7));
    assertEquals("{}", server.request(7).body);
  }

  @Test
  void aBatchWithAMistakeListsItsRows() {
    server.json(400, "{\"error\":{\"type\":\"invalid_request_error\",\"code\":\"invalid_request\",\"message\":\"row 2: amount is required\","
        + "\"param\":\"rows[1].amount\",\"details\":{\"invalid_rows\":1,\"rows\":[{\"row\":2,\"param\":\"amount\",\"message\":\"amount is required\"}]}}}");
    InvalidRequestException e = assertThrows(InvalidRequestException.class,
        () -> client.batches().create(map("type", "refunds", "rows", Arrays.asList(map("payment_id", "pay_1")))));
    assertEquals("amount", e.getDetails().path("rows").get(0).path("param").asText());
  }

  @Test
  void eventsAndCheckoutSession() {
    Event paid = event("payment_page_order.paid", order("ppo_1"));
    assertEquals("payment_page_order.paid", paid.getType());
    PaymentPageOrder o = paid.getDataObjectAsPaymentPageOrder();
    assertEquals("ppo_1", o.getId());
    assertEquals("pay_1", o.getPaymentId());
    Batch b = event("batch.completed", BATCH).getDataObjectAsBatch();
    assertEquals("bat_1", b.getId());
    assertEquals("December", b.getName());

    server.json(200, "{\"id\":\"cs_1\",\"object\":\"checkout_session\",\"payment_page_id\":\"ppg_1\"}");
    CheckoutSession cs = client.checkoutSessions().retrieve("cs_1");
    assertEquals("ppg_1", cs.getPaymentPageId());
    assertNull(cs.getPaymentLinkId());
  }

  private static Event event(String type, String object) {
    long ts = 1764399600L;
    byte[] payload = ("{\"id\":\"evt_1\",\"object\":\"event\",\"type\":\"" + type + "\",\"data\":{\"object\":" + object + "}}")
        .getBytes(StandardCharsets.UTF_8);
    return Webhook.constructEvent(payload, Webhook.generateTestSignatureHeader(payload, "whsec_x", ts), Long.toString(ts), "whsec_x",
        300, Clock.fixed(Instant.ofEpochSecond(ts), ZoneOffset.UTC));
  }
}

package io.paymesh;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertInstanceOf;
import static org.junit.jupiter.api.Assertions.assertNotEquals;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import io.paymesh.exception.ApiException;
import io.paymesh.exception.AuthenticationException;
import io.paymesh.exception.ConnectionException;
import io.paymesh.exception.IdempotencyException;
import io.paymesh.exception.InvalidRequestException;
import io.paymesh.exception.PayMeshException;
import io.paymesh.exception.PaymentException;
import io.paymesh.exception.PermissionException;
import io.paymesh.exception.RateLimitException;
import io.paymesh.model.AnalyticsBreakdown;
import io.paymesh.model.AnalyticsBreakdownDimension;
import io.paymesh.model.AnalyticsCustomers;
import io.paymesh.model.AnalyticsFunnel;
import io.paymesh.model.AnalyticsRevenue;
import io.paymesh.model.Coupon;
import io.paymesh.model.CustomerMessage;
import io.paymesh.model.CustomerPortalSession;
import io.paymesh.model.Dispute;
import io.paymesh.model.DisputeDefenseReason;
import io.paymesh.model.DisputeDocumentRequirement;
import io.paymesh.model.Invoice;
import io.paymesh.model.MessageEndpoint;
import io.paymesh.model.MessageEndpointTest;
import io.paymesh.model.MrrMovement;
import io.paymesh.model.MrrMovementKind;
import io.paymesh.model.NextAction;
import io.paymesh.model.NextActionType;
import io.paymesh.model.PayMeshObject;
import io.paymesh.model.Payment;
import io.paymesh.model.PaymentLink;
import io.paymesh.model.PaymentLinkAmountType;
import io.paymesh.model.PaymentMethod;
import io.paymesh.model.PaymentStatus;
import io.paymesh.model.PlanChangePreview;
import io.paymesh.model.Refund;
import io.paymesh.model.Subscription;
import io.paymesh.model.SubscriptionCharge;
import io.paymesh.model.SubscriptionMetrics;
import io.paymesh.model.SubscriptionMetricsPeriod;
import io.paymesh.model.UpiFlow;
import io.paymesh.net.Json;
import io.paymesh.param.CustomerPortalSessionCreateParams;
import io.paymesh.param.PaymentCreateParams;
import io.paymesh.param.RefundCreateParams;
import java.net.ServerSocket;
import java.net.http.HttpTimeoutException;
import java.time.Duration;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashSet;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.regex.Pattern;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.CsvSource;

class PayMeshClientTest {
  private static final Pattern UUID_V4 =
      Pattern.compile("^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$");
  private static final String PAYMENT = "{\"id\":\"pay_01\",\"object\":\"payment\",\"order_id\":\"order_12345\",\"amount\":250000,"
      + "\"currency\":\"INR\",\"status\":\"requires_customer_action\",\"outcome_uncertain\":false,"
      + "\"payment_method\":{\"type\":\"upi\",\"upi\":{\"flow\":\"intent\"}},\"provider\":\"cashfree\","
      + "\"next_action\":{\"type\":\"upi_intent\",\"upi_intent\":{\"intent_url\":\"upi://pay?pa=x&am=2500.00\","
      + "\"app_specific_urls\":{\"phonepe\":\"phonepe://pay?pa=x\"}}},\"checkout_url\":\"https://pm.example/checkout/cs_1\","
      + "\"metadata\":{\"k\":\"v\"},\"created_at\":\"2026-11-29T07:00:00.000Z\",\"livemode\":false}";

  private TestServer server;
  private final List<Duration> sleeps = new CopyOnWriteArrayList<>();
  private PayMeshClient client;

  @BeforeEach
  void setUp() throws Exception {
    server = new TestServer();
    client = PayMeshClient.builder().apiKey("sk_test_123").baseUrl(server.url() + "/").sleeper(sleeps::add).build();
  }

  @AfterEach
  void tearDown() {
    server.close();
  }

  private static PaymentCreateParams upiParams() {
    return PaymentCreateParams.builder()
        .amount(250000L)
        .currency("INR")
        .orderId("order_12345")
        .paymentMethod(PaymentMethod.upi(UpiFlow.INTENT))
        .returnUrl("https://merchant.example/payment-result")
        .build();
  }

  @Test
  void createPaymentSendsHeadersBodyAndParsesResponse() throws Exception {
    server.json(201, PAYMENT, "PayMesh-Idempotent-Replayed", "true");
    Payment p = client.payments().create(upiParams());

    assertEquals("pay_01", p.getId());
    assertEquals(PaymentStatus.REQUIRES_CUSTOMER_ACTION, p.getStatus());
    assertEquals(250000L, p.getAmount());
    assertEquals(UpiFlow.INTENT, p.getPaymentMethod().getUpi().getFlow());
    assertEquals(NextActionType.UPI_INTENT, p.getNextAction().getType());
    assertEquals("upi://pay?pa=x&am=2500.00", p.getNextAction().getUpiIntent().getIntentUrl());
    assertEquals("phonepe://pay?pa=x", p.getNextAction().getUpiIntent().getAppSpecificUrls().get("phonepe"));
    assertEquals("v", p.getMetadata().get("k"));
    assertTrue(p.getLastResponse().isIdempotentReplayed());
    assertEquals("req_hdr", p.getLastResponse().getRequestId());

    TestServer.Recorded r = server.request(0);
    assertEquals("POST", r.method);
    assertEquals("/v1/payments", r.path);
    assertEquals("Bearer sk_test_123", r.header("Authorization"));
    assertEquals("2026-12-01", r.header("PayMesh-Version"));
    assertEquals("java/" + PayMeshClient.VERSION, r.header("PayMesh-Client"));
    assertEquals("paymesh-java/" + PayMeshClient.VERSION, r.header("User-Agent"));
    // No telemetry (spec 13.1 #8): only these headers leave the SDK.
    Set<String> allowed = new HashSet<>(Arrays.asList("accept", "authorization", "content-length", "content-type", "host",
        "idempotency-key", "paymesh-client", "paymesh-version", "user-agent"));
    assertTrue(allowed.containsAll(r.headers.keySet()), r.headers.keySet().toString());
    assertNull(r.header("PayMesh-Tenant"));
    assertEquals("application/json", r.header("Content-Type"));
    assertTrue(UUID_V4.matcher(r.header("Idempotency-Key")).matches(), r.header("Idempotency-Key"));
    JsonNode body = Json.MAPPER.readTree(r.body);
    assertEquals(250000, body.get("amount").asInt());
    assertEquals("order_12345", body.get("order_id").asText());
    assertEquals("upi", body.at("/payment_method/type").asText());
    assertEquals("intent", body.at("/payment_method/upi/flow").asText());
    assertFalse(body.get("payment_method").has("card"), "nulls are omitted");
  }

  @Test
  void callerSuppliedIdempotencyKeyAndVersion() {
    server.json(201, PAYMENT);
    client.payments().create(upiParams(),
        RequestOptions.builder().idempotencyKey("order_12345-attempt-1").apiVersion("2027-01-01").build());
    assertEquals("order_12345-attempt-1", server.request(0).header("Idempotency-Key"));
    assertEquals("2027-01-01", server.request(0).header("PayMesh-Version"));
  }

  @Test
  void eachCallGetsItsOwnKey() {
    server.json(201, PAYMENT).json(201, PAYMENT);
    client.payments().create(upiParams());
    client.payments().create(upiParams());
    assertNotEquals(server.request(0).header("Idempotency-Key"), server.request(1).header("Idempotency-Key"));
  }

  @Test
  void getHasNoIdempotencyKeyAndEncodesQuery() {
    server.json(200, PAYMENT).json(200, "{\"object\":\"list\",\"data\":[],\"has_more\":false,\"next_cursor\":null}");
    client.payments().retrieve("pay_01/x", RequestOptions.builder().expand("attempts", "refunds").build());
    Map<String, Object> filters = new LinkedHashMap<>();
    filters.put("status", "succeeded");
    Map<String, Object> created = new LinkedHashMap<>();
    created.put("gte", "2026-12-01T00:00:00Z");
    filters.put("created", created);
    filters.put("outcome_uncertain", false);
    filters.put("order_id", "order 1");
    client.payments().list(filters);

    TestServer.Recorded r0 = server.request(0);
    assertEquals("GET", r0.method);
    assertNull(r0.header("Idempotency-Key"));
    assertEquals("/v1/payments/pay_01%2Fx", r0.path);
    assertEquals("expand%5B%5D=attempts&expand%5B%5D=refunds", r0.rawQuery);
    assertEquals("status=succeeded&created%5Bgte%5D=2026-12-01T00%3A00%3A00Z&outcome_uncertain=false&order_id=order%201",
        server.request(1).rawQuery);
  }

  @Test
  void retriesOn503WithSameIdempotencyKey() {
    server.error(503, "api_error", "service_unavailable").json(201, PAYMENT);
    client.payments().create(upiParams());
    assertEquals(2, server.requests.size());
    String key = server.request(0).header("Idempotency-Key");
    assertEquals(key, server.request(1).header("Idempotency-Key"));
    assertEquals(1, sleeps.size());
    // full jitter: [0, 500 ms) before the first retry (exact formula: ApiRequestorTest)
    assertTrue(sleeps.get(0).toMillis() >= 0 && sleeps.get(0).toMillis() < 500, sleeps.toString());
  }

  @Test
  void retriesAfterConnectionDropWithSameIdempotencyKey() {
    server.drop().json(201, PAYMENT);
    Payment p = client.payments().create(upiParams());
    assertEquals("pay_01", p.getId());
    assertTrue(server.requests.size() >= 2);
    String key = server.request(0).header("Idempotency-Key");
    for (TestServer.Recorded r : server.requests) {
      assertEquals(key, r.header("Idempotency-Key"));
    }
  }

  @Test
  void givesUpAfterTwoRetriesWhenUnreachable() throws Exception {
    int port;
    try (ServerSocket s = new ServerSocket(0)) {
      port = s.getLocalPort();
    }
    PayMeshClient dead = PayMeshClient.builder().apiKey("sk_test_123").baseUrl("http://127.0.0.1:" + port)
        .sleeper(sleeps::add).build();
    ConnectionException e = assertThrows(ConnectionException.class, () -> dead.payments().create(upiParams()));
    assertTrue(e.isRetryable());
    assertEquals("connection_error", e.getCode());
    assertEquals(2, sleeps.size());
  }

  @Test
  void fiveHundredsExhaustRetries() {
    for (int i = 0; i < 3; i++) {
      server.json(500, "{\"error\":{\"type\":\"api_error\",\"code\":\"internal_error\",\"message\":\"boom\","
          + "\"request_id\":\"req_body\",\"retryable\":true}}");
    }
    ApiException e = assertThrows(ApiException.class, () -> client.payments().capture("pay_01"));
    assertEquals("internal_error", e.getCode());
    assertEquals("req_body", e.getRequestId());
    assertEquals(500, e.getStatusCode());
    assertTrue(e.isRetryable());
    assertEquals(3, server.requests.size());
  }

  @Test
  void doesNotRetryValidationErrors() {
    server.json(400, "{\"error\":{\"type\":\"invalid_request_error\",\"code\":\"amount_invalid\",\"message\":\"amount must be positive\","
        + "\"param\":\"amount\",\"request_id\":\"req_01\",\"retryable\":false,\"doc_url\":\"https://docs.paymesh.example/errors#amount_invalid\"}}");
    InvalidRequestException e = assertThrows(InvalidRequestException.class, () -> client.payments().create(upiParams()));
    assertEquals("amount_invalid", e.getCode());
    assertEquals("amount", e.getParam());
    assertEquals("req_01", e.getRequestId());
    assertFalse(e.isRetryable());
    assertEquals("invalid_request_error", e.getType());
    assertEquals("https://docs.paymesh.example/errors#amount_invalid", e.getDocUrl());
    assertEquals("amount must be positive", e.getMessage());
    assertEquals(1, server.requests.size());
    assertTrue(sleeps.isEmpty());
  }

  @Test
  void honoursRetryAfterOn429() {
    server.error(429, "rate_limit_error", "rate_limited", "Retry-After", "2").json(200, PAYMENT);
    client.payments().retrieve("pay_01");
    assertEquals(Arrays.asList(Duration.ofSeconds(2)), sleeps);
  }

  @Test
  void rateLimitedAfterRetries() {
    server.error(429, "rate_limit_error", "rate_limited").error(429, "rate_limit_error", "rate_limited")
        .error(429, "rate_limit_error", "rate_limited");
    assertThrows(RateLimitException.class, () -> client.events().list(null));
    assertEquals(3, server.requests.size());
  }

  @Test
  void retriesIdempotencyInProgressConflict() {
    server.error(409, "invalid_request_error", "idempotency_request_in_progress", "Retry-After", "1").json(201, PAYMENT);
    client.payments().create(upiParams(), RequestOptions.builder().idempotencyKey("k1").build());
    assertEquals(Arrays.asList(Duration.ofSeconds(1)), sleeps);
    assertEquals("k1", server.request(1).header("Idempotency-Key"));
  }

  @Test
  void doesNotRetryOtherConflicts() {
    server.error(409, "invalid_request_error", "state_transition_invalid");
    assertThrows(InvalidRequestException.class, () -> client.payments().capture("pay_01"));
    assertEquals(1, server.requests.size());
  }

  @ParameterizedTest
  @CsvSource({
    "401, authentication_error, authentication_failed, AuthenticationException",
    "403, permission_error, permission_denied, PermissionException",
    "404, invalid_request_error, resource_missing, InvalidRequestException",
    "422, invalid_request_error, idempotency_key_reused, IdempotencyException",
    "400, invalid_request_error, idempotency_key_required, IdempotencyException",
    "422, invalid_request_error, routing_no_eligible_provider, InvalidRequestException",
    "402, payment_error, risk_blocked, PaymentException",
  })
  void mapsErrorsToTypedExceptions(int status, String type, String code, String expected) {
    PayMeshClient noRetry = PayMeshClient.builder().apiKey("sk_test_123").baseUrl(server.url()).maxRetries(0).build();
    server.error(status, type, code);
    PayMeshException e = assertThrows(PayMeshException.class, () -> noRetry.payments().create(upiParams()));
    assertEquals(expected, e.getClass().getSimpleName());
    assertEquals(code, e.getCode());
    assertEquals(status, e.getStatusCode());
    assertEquals("req_hdr", e.getRequestId(), "falls back to the PayMesh-Request-Id header");
  }

  @Test
  void typedExceptionHierarchy() {
    assertInstanceOf(PayMeshException.class, new AuthenticationException("x", new PayMeshException.Builder(), null));
    assertInstanceOf(PayMeshException.class, new PermissionException("x", new PayMeshException.Builder(), null));
    assertInstanceOf(PayMeshException.class, new IdempotencyException("x", new PayMeshException.Builder(), null));
    // PaymentException (402) is an ApiException, so catch (ApiException e) keeps working.
    assertInstanceOf(ApiException.class, new PaymentException("x", new PayMeshException.Builder(), null));
  }

  @Test
  void toleratesUnknownEnumValuesAndFields() {
    server.json(200, "{\"id\":\"pay_02\",\"object\":\"payment\",\"status\":\"some_future_status\",\"amount\":1,"
        + "\"brand_new_field\":{\"a\":1},\"next_action\":{\"type\":\"future_action\",\"future_action\":{}},"
        + "\"payment_method\":{\"type\":\"upi\",\"upi\":{\"flow\":\"teleport\"}}}");
    Payment p = client.payments().retrieve("pay_02");
    assertEquals(PaymentStatus.UNKNOWN, p.getStatus());
    assertEquals("some_future_status", p.getRawString("status"));
    assertEquals(NextActionType.UNKNOWN, p.getNextAction().getType());
    assertEquals("future_action", p.getNextAction().getTypeRaw());
    assertEquals(UpiFlow.UNKNOWN, p.getPaymentMethod().getUpi().getFlow());
    assertEquals(1, p.getRawJson().at("/brand_new_field/a").asInt());
  }

  @Test
  void parsesEveryNextActionType() throws Exception {
    String[] actions = {
      "{\"type\":\"redirect\",\"redirect\":{\"url\":\"https://acs.example\",\"method\":\"POST\",\"form_fields\":{\"PaReq\":\"abc\"}}}",
      "{\"type\":\"upi_qr\",\"upi_qr\":{\"qr_payload\":\"upi://pay?pa=x\",\"expires_at\":\"2026-12-04T10:10:00.000Z\"}}",
      "{\"type\":\"upi_collect_pending\",\"upi_collect_pending\":{\"vpa_masked\":\"cu****@ok\",\"expires_at\":\"2026-12-04T10:10:00.000Z\"}}",
      "{\"type\":\"sdk_handoff\",\"sdk_handoff\":{\"provider\":\"stripe\",\"client_payload\":{\"client_secret\":\"pi_1_secret_2\"},\"sdk_min_version\":\"3\"}}",
      "{\"type\":\"display_bank_transfer\",\"display_bank_transfer\":{\"account_number\":\"2223330001\",\"ifsc\":\"UTIB0CCH274\",\"reference\":\"R1\"}}",
      "{\"type\":\"await_otp\",\"await_otp\":{\"otp_length\":6,\"resend_after\":30}}",
    };
    List<NextAction> parsed = new ArrayList<>();
    for (String a : actions) {
      parsed.add(Json.MAPPER.readValue(a, NextAction.class));
    }
    assertEquals("PaReq", parsed.get(0).getRedirect().getFormFields().keySet().iterator().next());
    assertEquals("POST", parsed.get(0).getRedirect().getMethod());
    assertEquals("upi://pay?pa=x", parsed.get(1).getUpiQr().getQrPayload());
    assertEquals("cu****@ok", parsed.get(2).getUpiCollectPending().getVpaMasked());
    assertEquals("pi_1_secret_2", parsed.get(3).getSdkHandoff().getClientPayload().get("client_secret").asText());
    assertEquals("UTIB0CCH274", parsed.get(4).getDisplayBankTransfer().getIfsc());
    assertEquals(Integer.valueOf(6), parsed.get(5).getAwaitOtp().getOtpLength());
    assertEquals(NextActionType.AWAIT_OTP, parsed.get(5).getType());
  }

  @Test
  void autoPaginationFollowsNextCursor() {
    server.json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"pay_3\",\"status\":\"succeeded\"},{\"id\":\"pay_2\",\"status\":\"succeeded\"}],"
        + "\"has_more\":true,\"next_cursor\":\"pay_2\"}");
    server.json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"pay_1\",\"status\":\"failed\"}],\"has_more\":false,\"next_cursor\":null}");
    Map<String, Object> params = new LinkedHashMap<>();
    params.put("limit", 2);
    PagedList<Payment> page = client.payments().list(params);
    assertEquals(2, page.getData().size());
    assertTrue(page.hasMore());
    List<String> ids = new ArrayList<>();
    for (Payment p : page.autoPagingIterable()) {
      ids.add(p.getId());
    }
    assertEquals(Arrays.asList("pay_3", "pay_2", "pay_1"), ids);
    assertEquals("limit=2&starting_after=pay_2", server.request(1).rawQuery);
  }

  @Test
  void invoicesCreateListAndCreditNote() {
    String inv = "{\"id\":\"inv_1\",\"object\":\"invoice\",\"kind\":\"invoice\",\"status\":\"issued\",\"number\":\"INV-2627-00001\","
        + "\"amount\":118000,\"taxable_amount\":100000,\"tax_amount\":18000,\"lines\":[{\"description\":\"Plan\",\"quantity\":1,"
        + "\"amount\":118000,\"tax_rate\":1800}],\"taxes\":[{\"name\":\"CGST\",\"rate\":\"9\",\"amount\":9000}],"
        + "\"seller\":{\"name\":\"Shop\",\"address\":{\"state\":\"Karnataka\",\"country\":\"IN\"}},"
        + "\"place_of_supply\":{\"code\":\"29\",\"name\":\"Karnataka\"},\"livemode\":false}";
    server.json(201, inv)
        .json(200, "{\"object\":\"list\",\"data\":[" + inv + "],\"has_more\":true,\"next_cursor\":\"inv_1\"}")
        .json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"inv_2\",\"kind\":\"credit_note\"}],\"has_more\":false,\"next_cursor\":null}")
        .json(201, "{\"id\":\"inv_3\",\"kind\":\"credit_note\",\"invoice_id\":\"inv_1\"}")
        .json(200, inv);
    Invoice i = client.invoices().create("pay_01", null);
    assertEquals("INV-2627-00001", i.getNumber());
    assertEquals(18000L, i.getTaxAmount());
    assertEquals(Integer.valueOf(1800), i.getLines().get(0).getTaxRate());
    assertEquals("9", i.getTaxes().get(0).getRate());
    assertEquals("IN", i.getSeller().getAddress().getCountry());
    assertEquals("29", i.getPlaceOfSupply().getCode());
    assertNull(i.getBuyer());

    Map<String, Object> filters = new LinkedHashMap<>();
    filters.put("kind", "credit_note");
    List<String> ids = new ArrayList<>();
    for (Invoice x : client.invoices().list(filters).autoPagingIterable()) {
      ids.add(x.getId());
    }
    assertEquals(Arrays.asList("inv_1", "inv_2"), ids);
    Map<String, Object> credit = new LinkedHashMap<>();
    credit.put("amount", 500);
    credit.put("reason", "Discount");
    assertEquals("inv_1", client.invoices().createCreditNote("inv_1", credit).getInvoiceId());
    client.invoices().retrieve("inv_1", RequestOptions.builder().expand("customer_pii").build());

    assertEquals("/v1/payments/pay_01/invoice", server.request(0).path);
    assertEquals("{}", server.request(0).body);
    assertEquals("kind=credit_note&starting_after=inv_1", server.request(2).rawQuery);
    assertEquals("POST /v1/invoices/inv_1/credit_notes", server.request(3).method + " " + server.request(3).path);
    assertEquals("{\"amount\":500,\"reason\":\"Discount\"}", server.request(3).body);
    assertEquals("expand%5B%5D=customer_pii", server.request(4).rawQuery);
  }

  @Test
  void subscriptionProration() {
    String lines = "[{\"description\":\"Unused time on Gold\",\"amount\":-24145,\"period_start\":\"2027-01-27T04:30:00.000Z\"},"
        + "{\"description\":\"Remaining time on Platinum\",\"amount\":38710}]";
    server.json(200, "{\"object\":\"plan_change_preview\",\"plan_id\":\"plan_2\",\"proration\":" + lines
            + ",\"proration_amount\":14565,\"next_payment_amount\":94565,\"currency\":\"INR\"}")
        .json(200, "{\"id\":\"sub_1\",\"object\":\"subscription\",\"pending_amount\":14565,\"pending_lines\":" + lines + "}")
        .json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"sch_1\",\"amount\":0,\"status\":\"paid\",\"lines\":" + lines
            + "}],\"has_more\":false,\"next_cursor\":null}");
    PlanChangePreview p = client.subscriptions().previewPlanChange("sub_1", "plan_2");
    assertEquals(14565L, p.getProrationAmount());
    assertEquals(94565L, p.getNextPaymentAmount());
    assertEquals(-24145L, p.getProration().get(0).getAmount());
    assertEquals("2027-01-27T04:30:00.000Z", p.getProration().get(0).getPeriodStart());
    Map<String, Object> change = new LinkedHashMap<>();
    change.put("plan_id", "plan_2");
    change.put("proration", "next_payment");
    Subscription s = client.subscriptions().update("sub_1", change);
    assertEquals(14565L, s.getPendingAmount());
    assertEquals("Remaining time on Platinum", s.getPendingLines().get(1).getDescription());
    SubscriptionCharge c = client.subscriptions().listCharges("sub_1", null).getData().get(0);
    assertEquals(0L, c.getAmount());
    assertEquals(2, c.getLines().size());

    assertEquals("GET /v1/subscriptions/sub_1/plan_change_preview", server.request(0).method + " " + server.request(0).path);
    assertEquals("plan_id=plan_2", server.request(0).rawQuery);
    assertEquals("{\"plan_id\":\"plan_2\",\"proration\":\"next_payment\"}", server.request(1).body);
  }

  @Test
  void coupons() {
    String coupon = "{\"id\":\"cpn_1\",\"object\":\"coupon\",\"code\":\"WELCOME10\",\"name\":\"Welcome\",\"percent_off\":1000,"
        + "\"duration\":\"repeating\",\"duration_periods\":2,\"times_redeemed\":0,\"active\":true}";
    server.json(201, coupon)
        .json(200, "{\"object\":\"list\",\"data\":[" + coupon + "],\"has_more\":true,\"next_cursor\":\"cpn_1\"}")
        .json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"cpn_2\",\"amount_off\":5000,\"currency\":\"INR\",\"duration\":\"forever\"}],"
            + "\"has_more\":false,\"next_cursor\":null}")
        .json(200, coupon)
        .json(200, "{\"id\":\"sub_1\",\"object\":\"subscription\",\"coupon_id\":\"cpn_1\",\"coupon_periods_left\":2}")
        .json(200, "{\"id\":\"sub_1\",\"object\":\"subscription\"}");
    Map<String, Object> create = new LinkedHashMap<>();
    create.put("code", "welcome10");
    create.put("name", "Welcome");
    create.put("percent_off", 1000);
    create.put("duration", "once");
    Coupon c = client.coupons().create(create);
    assertEquals(1000, c.getPercentOff());
    assertNull(c.getAmountOff());
    assertEquals(2, c.getDurationPeriods());
    Map<String, Object> filter = new LinkedHashMap<>();
    filter.put("active", true);
    List<String> ids = new ArrayList<>();
    for (Coupon x : client.coupons().list(filter).autoPagingIterable()) {
      ids.add(x.getId());
    }
    assertEquals(Arrays.asList("cpn_1", "cpn_2"), ids);
    Map<String, Object> off = new LinkedHashMap<>();
    off.put("active", false);
    client.coupons().update("cpn_1", off);
    Map<String, Object> give = new LinkedHashMap<>();
    give.put("coupon", "WELCOME10");
    Subscription s = client.subscriptions().update("sub_1", give);
    assertEquals("cpn_1", s.getCouponId());
    assertEquals(2, s.getCouponPeriodsLeft());
    Map<String, Object> remove = new LinkedHashMap<>();
    remove.put("coupon", null);
    assertNull(client.subscriptions().update("sub_1", remove).getCouponId());

    assertEquals("POST /v1/coupons", server.request(0).method + " " + server.request(0).path);
    assertEquals("{\"code\":\"welcome10\",\"name\":\"Welcome\",\"percent_off\":1000,\"duration\":\"once\"}", server.request(0).body);
    assertEquals("GET /v1/coupons", server.request(1).method + " " + server.request(1).path);
    assertEquals("active=true&starting_after=cpn_1", server.request(2).rawQuery);
    assertEquals("PATCH /v1/coupons/cpn_1", server.request(3).method + " " + server.request(3).path);
    assertEquals("{\"active\":false}", server.request(3).body);
    assertEquals("{\"coupon\":\"WELCOME10\"}", server.request(4).body);
    assertEquals("{\"coupon\":null}", server.request(5).body);
  }

  @Test
  void paymentLinks() {
    String link = "{\"id\":\"plink_1\",\"object\":\"payment_link\",\"amount\":100000,\"currency\":\"INR\",\"status\":\"active\","
        + "\"reference\":\"INV-42\",\"accept_partial\":true,\"min_partial_amount\":20000,\"amount_paid\":30000,"
        + "\"amount_due\":70000,\"reminder_days\":[3,7],\"remind_before_expiry\":true,"
        + "\"next_reminder_at\":\"2026-12-13T07:00:00.000Z\",\"reminders_sent\":1,\"livemode\":true}";
    server.json(201, link)
        .json(200, "{\"object\":\"list\",\"data\":[" + link + "],\"has_more\":false,\"next_cursor\":null}")
        .json(200, link)
        .json(200, "{\"id\":\"plink_1\",\"object\":\"payment_link\",\"status\":\"active\",\"accept_partial\":false,"
            + "\"amount_paid\":0,\"remind_before_expiry\":false,\"next_reminder_at\":null,\"reminders_sent\":0}")
        .json(200, link);
    Map<String, Object> create = new LinkedHashMap<>();
    create.put("amount", 100000);
    create.put("currency", "INR");
    create.put("reference", "INV-42");
    create.put("accept_partial", true);
    create.put("min_partial_amount", 20000);
    create.put("customer_notify", Map.of("email", "a@example.com"));
    create.put("reminder_days", Arrays.asList(3, 7));
    create.put("remind_before_expiry", true);
    create.put("expires_at", "2027-01-01T00:00:00.000Z");
    PaymentLink l = client.paymentLinks().create(create);
    assertEquals("INV-42", l.getReference());
    assertTrue(l.isAcceptPartial());
    assertEquals(20000L, l.getMinPartialAmount());
    assertEquals(30000L, l.getAmountPaid());
    assertEquals(70000L, l.getAmountDue());
    assertEquals(Arrays.asList(3, 7), l.getReminderDays());
    assertTrue(l.isRemindBeforeExpiry());
    assertEquals("2026-12-13T07:00:00.000Z", l.getNextReminderAt());
    assertEquals(1, l.getRemindersSent());

    Map<String, Object> filter = new LinkedHashMap<>();
    filter.put("status", "active");
    filter.put("reference", "INV-42");
    filter.put("accept_partial", true);
    Map<String, Object> created = new LinkedHashMap<>();
    created.put("gte", "2026-12-01T00:00:00.000Z");
    created.put("lt", "2027-01-01T00:00:00.000Z");
    filter.put("created", created);
    assertEquals("plink_1", client.paymentLinks().list(filter).getData().get(0).getId());

    Map<String, Object> change = new LinkedHashMap<>();
    change.put("description", "Invoice 42");
    change.put("max_uses", 5);
    change.put("reminder_days", Arrays.asList(10));
    change.put("remind_before_expiry", false);
    client.paymentLinks().update("plink_1", change);
    Map<String, Object> clear = new LinkedHashMap<>();
    clear.put("expires_at", null);
    clear.put("max_uses", null);
    clear.put("customer_notify", null);
    clear.put("reference", null);
    clear.put("min_partial_amount", null);
    clear.put("reminder_days", null);
    PaymentLink cleared = client.paymentLinks().update("plink_1", clear);
    assertNull(cleared.getReference());
    assertNull(cleared.getAmountDue());
    assertNull(cleared.getNextReminderAt());
    assertFalse(cleared.isAcceptPartial());
    assertTrue(clear.containsKey("reference") && clear.get("reference") == null); // caller's map unchanged
    assertEquals("active", client.paymentLinks().activate("plink_1").getStatus());

    assertEquals("POST /v1/payment_links", server.request(0).method + " " + server.request(0).path);
    assertEquals("{\"amount\":100000,\"currency\":\"INR\",\"reference\":\"INV-42\",\"accept_partial\":true,"
        + "\"min_partial_amount\":20000,\"customer_notify\":{\"email\":\"a@example.com\"},\"reminder_days\":[3,7],"
        + "\"remind_before_expiry\":true,\"expires_at\":\"2027-01-01T00:00:00.000Z\"}", server.request(0).body);
    assertEquals("GET /v1/payment_links", server.request(1).method + " " + server.request(1).path);
    assertEquals("status=active&reference=INV-42&accept_partial=true&created%5Bgte%5D=2026-12-01T00%3A00%3A00.000Z"
        + "&created%5Blt%5D=2027-01-01T00%3A00%3A00.000Z", server.request(1).rawQuery);
    assertEquals("PATCH /v1/payment_links/plink_1", server.request(2).method + " " + server.request(2).path);
    assertEquals("{\"description\":\"Invoice 42\",\"max_uses\":5,\"reminder_days\":[10],\"remind_before_expiry\":false}",
        server.request(2).body);
    assertEquals("PATCH /v1/payment_links/plink_1", server.request(3).method + " " + server.request(3).path);
    assertEquals("{\"expires_at\":null,\"max_uses\":null,\"customer_notify\":null,\"reference\":null,"
        + "\"min_partial_amount\":null,\"reminder_days\":null}", server.request(3).body);
    assertEquals("POST /v1/payment_links/plink_1/activate", server.request(4).method + " " + server.request(4).path);
    assertEquals("{}", server.request(4).body);
  }

  @Test
  void paymentLinkCustomerChoice() {
    String link = "{\"id\":\"plink_2\",\"object\":\"payment_link\",\"amount\":50000,\"currency\":\"INR\",\"status\":\"active\","
        + "\"accept_partial\":false,\"amount_paid\":0,\"amount_type\":\"customer_choice\",\"min_amount\":10000,"
        + "\"max_amount\":500000,\"presets\":[25000,50000,100000],\"livemode\":false}";
    server.json(201, link)
        .json(200, link)
        .json(200, "{\"id\":\"plink_2\",\"object\":\"payment_link\",\"amount_type\":\"customer_choice\"}")
        .json(200, "{\"id\":\"plink_3\",\"object\":\"payment_link\",\"amount_type\":\"fixed\"}");
    Map<String, Object> create = new LinkedHashMap<>();
    create.put("amount", 50000);
    create.put("currency", "INR");
    create.put("max_uses", 100);
    create.put("amount_type", PaymentLinkAmountType.CUSTOMER_CHOICE.getValue());
    create.put("min_amount", 10000);
    create.put("max_amount", 500000);
    create.put("presets", Arrays.asList(100000, 25000, 50000));
    PaymentLink l = client.paymentLinks().create(create);
    assertEquals(PaymentLinkAmountType.CUSTOMER_CHOICE, l.getAmountType());
    assertEquals(10000L, l.getMinAmount());
    assertEquals(500000L, l.getMaxAmount());
    assertEquals(Arrays.asList(25000L, 50000L, 100000L), l.getPresets());

    Map<String, Object> change = new LinkedHashMap<>();
    change.put("min_amount", 20000);
    change.put("max_amount", 400000);
    change.put("presets", Arrays.asList(30000));
    client.paymentLinks().update("plink_2", change);
    Map<String, Object> clear = new LinkedHashMap<>();
    clear.put("min_amount", null);
    clear.put("max_amount", null);
    clear.put("presets", null);
    PaymentLink cleared = client.paymentLinks().update("plink_2", clear);
    assertNull(cleared.getMinAmount());
    assertNull(cleared.getMaxAmount());
    assertNull(cleared.getPresets());
    assertEquals(PaymentLinkAmountType.FIXED, client.paymentLinks().retrieve("plink_3").getAmountType());

    assertEquals("{\"amount\":50000,\"currency\":\"INR\",\"max_uses\":100,\"amount_type\":\"customer_choice\","
        + "\"min_amount\":10000,\"max_amount\":500000,\"presets\":[100000,25000,50000]}", server.request(0).body);
    assertEquals("PATCH /v1/payment_links/plink_2", server.request(1).method + " " + server.request(1).path);
    assertEquals("{\"min_amount\":20000,\"max_amount\":400000,\"presets\":[30000]}", server.request(1).body);
    assertEquals("{\"min_amount\":null,\"max_amount\":null,\"presets\":null}", server.request(2).body);
    assertEquals(PaymentLinkAmountType.UNKNOWN, PaymentLinkAmountType.fromValue("brand_new"));
  }

  @Test
  void disputeDefenseReasons() {
    server.json(200, "{\"id\":\"dsp_1\",\"object\":\"dispute\",\"status\":\"needs_response\","
            + "\"evidence\":{\"file_ids\":[\"file_1\"],\"evidence\":{},\"defense_reason\":\"SupplyDefenseMaterial\","
            + "\"document_types\":{\"file_1\":\"DefenseMaterial\"}},"
            + "\"answer\":{\"evidence\":true,\"accept\":true,\"file_types\":[],\"one_file_per_type\":false,\"file_required\":true,"
            + "\"max_text\":0,\"max_file_bytes\":2000000,\"defense_reasons\":true,\"no_text\":true,"
            + "\"content_types\":[\"application/pdf\",\"image/jpeg\",\"image/tiff\"]}}")
        .json(200, "{\"object\":\"list\",\"data\":[{\"object\":\"defense_reason\",\"code\":\"SupplyDefenseMaterial\",\"satisfied\":false,"
            + "\"documents\":[{\"code\":\"GoodsOrServicesProvided\",\"requirement\":\"required\",\"available\":true},"
            + "{\"code\":\"DefenseMaterial\",\"requirement\":\"one_or_more\"},{\"code\":\"X\",\"requirement\":\"brand_new\"}]},"
            + "{\"object\":\"defense_reason\",\"code\":\"WithdrawalOfTheDispute\",\"satisfied\":true,\"documents\":[]}],"
            + "\"has_more\":false,\"next_cursor\":null}")
        .json(200, "{\"id\":\"dsp_1\",\"object\":\"dispute\"}")
        .json(200, "{\"id\":\"rr_1\",\"object\":\"reconciliation_run\",\"origin\":\"provider_report\"}");
    Dispute d = client.disputes().retrieve("dsp_1");
    assertTrue(d.getAnswer().isDefenseReasons());
    assertTrue(d.getAnswer().isNoText());
    assertEquals(Arrays.asList("application/pdf", "image/jpeg", "image/tiff"), d.getAnswer().getContentTypes());
    assertEquals(2000000L, d.getAnswer().getMaxFileBytes());
    assertEquals("SupplyDefenseMaterial", d.getEvidence().getDefenseReason());
    assertEquals("DefenseMaterial", d.getEvidence().getDocumentTypes().get("file_1"));
    assertFalse(d.getEvidence().isHandledExternally());

    PagedList<DisputeDefenseReason> reasons = client.disputes().listDefenseReasons("dsp_1");
    assertEquals(2, reasons.getData().size());
    DisputeDefenseReason first = reasons.getData().get(0);
    assertEquals("SupplyDefenseMaterial", first.getCode());
    assertFalse(first.isSatisfied());
    assertEquals(DisputeDocumentRequirement.REQUIRED, first.getDocuments().get(0).getRequirement());
    assertTrue(first.getDocuments().get(0).isAvailable());
    assertEquals(DisputeDocumentRequirement.ONE_OR_MORE, first.getDocuments().get(1).getRequirement());
    assertFalse(first.getDocuments().get(1).isAvailable());
    assertEquals(DisputeDocumentRequirement.UNKNOWN, first.getDocuments().get(2).getRequirement());
    assertTrue(reasons.getData().get(1).isSatisfied());

    Map<String, Object> evidence = new LinkedHashMap<>();
    evidence.put("file_ids", Arrays.asList("file_1"));
    evidence.put("defense_reason", "SupplyDefenseMaterial");
    evidence.put("document_types", Map.of("file_1", "DefenseMaterial"));
    client.disputes().submitEvidence("dsp_1", evidence);
    assertEquals("provider_report", client.admin().reconciliation().retrieveRun("rr_1").get("origin").asText());

    assertEquals("GET /v1/disputes/dsp_1/defense_reasons", server.request(1).method + " " + server.request(1).path);
    assertEquals("POST /v1/disputes/dsp_1/evidence", server.request(2).method + " " + server.request(2).path);
    assertEquals("{\"file_ids\":[\"file_1\"],\"defense_reason\":\"SupplyDefenseMaterial\",\"document_types\":{\"file_1\":\"DefenseMaterial\"}}",
        server.request(2).body);
  }

  @Test
  void subscriptionMetricsAndMrrMovements() {
    server.json(200, "{\"object\":\"subscription_metrics\",\"currency\":\"INR\",\"timezone\":\"Asia/Kolkata\",\"interval\":\"month\","
            + "\"from\":\"2026-10-31T18:30:00Z\",\"to\":\"2026-12-31T18:30:00Z\","
            + "\"current\":{\"mrr\":150000,\"arr\":1800000,\"subscriptions\":3,\"customers\":2,\"arpu\":75000},\"periods\":["
            + "{\"start\":\"2026-10-31T18:30:00Z\",\"end\":\"2026-11-30T18:30:00Z\",\"mrr_start\":0,\"mrr_end\":200000,\"new\":200000,"
            + "\"expansion\":0,\"reactivation\":0,\"contraction\":0,\"churn\":0,\"net_new\":200000,\"subscriptions_start\":0,"
            + "\"subscriptions_end\":4,\"new_subscriptions\":4,\"churned_subscriptions\":0,\"subscription_churn_rate\":null,"
            + "\"revenue_churn_rate\":null},"
            + "{\"start\":\"2026-11-30T18:30:00Z\",\"end\":\"2026-12-31T18:30:00Z\",\"mrr_start\":200000,\"mrr_end\":150000,\"new\":0,"
            + "\"expansion\":10000,\"reactivation\":0,\"contraction\":-10000,\"churn\":-50000,\"net_new\":-50000,"
            + "\"subscriptions_start\":4,\"subscriptions_end\":3,\"new_subscriptions\":0,\"churned_subscriptions\":1,"
            + "\"subscription_churn_rate\":0.25,\"revenue_churn_rate\":0.3}]}")
        .json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"mrrm_2\",\"object\":\"mrr_movement\",\"subscription_id\":\"sub_1\","
            + "\"customer_id\":\"cus_1\",\"plan_id\":\"plan_1\",\"currency\":\"INR\",\"kind\":\"churn\",\"mrr_delta\":-50000,"
            + "\"mrr_after\":0,\"subscriber_delta\":-1,\"status\":\"cancelled\",\"occurred_at\":\"2026-12-05T10:00:00Z\",\"livemode\":false}],"
            + "\"has_more\":true,\"next_cursor\":\"mrrm_2\"}")
        .json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"mrrm_1\",\"object\":\"mrr_movement\",\"kind\":\"downgrade\","
            + "\"mrr_delta\":-100,\"subscriber_delta\":0}],\"has_more\":false,\"next_cursor\":null}");

    Map<String, Object> params = new LinkedHashMap<>();
    params.put("interval", "month");
    params.put("currency", "INR");
    params.put("from", "2026-11-01T00:00:00Z");
    params.put("to", "2026-12-31T00:00:00Z");
    SubscriptionMetrics m = client.admin().analytics().subscriptionMetrics(params);
    assertEquals("INR", m.getCurrency());
    assertEquals("Asia/Kolkata", m.getTimezone());
    assertEquals("2026-10-31T18:30:00Z", m.getFrom());
    assertEquals(150000L, m.getCurrent().getMrr());
    assertEquals(1800000L, m.getCurrent().getArr());
    assertEquals(3, m.getCurrent().getSubscriptions());
    assertEquals(75000L, m.getCurrent().getArpu());
    SubscriptionMetricsPeriod first = m.getPeriods().get(0);
    assertEquals(200000L, first.getNew());
    assertNull(first.getSubscriptionChurnRate());
    assertNull(first.getRevenueChurnRate());
    SubscriptionMetricsPeriod second = m.getPeriods().get(1);
    assertEquals(-50000L, second.getChurn());
    assertEquals(-10000L, second.getContraction());
    assertEquals(-50000L, second.getNetNew());
    assertEquals(150000L, second.getMrrEnd());
    assertEquals(0.25, second.getSubscriptionChurnRate());
    assertEquals(0.3, second.getRevenueChurnRate());

    Map<String, Object> filters = new LinkedHashMap<>();
    filters.put("limit", 1);
    filters.put("kind", MrrMovementKind.CHURN.getValue());
    filters.put("subscription_id", "sub_1");
    PagedList<MrrMovement> page = client.admin().analytics().listMrrMovements(filters);
    MrrMovement mv = page.getData().get(0);
    assertEquals(MrrMovementKind.CHURN, mv.getKind());
    assertEquals(-50000L, mv.getMrrDelta());
    assertEquals(-1, mv.getSubscriberDelta());
    assertEquals("sub_1", mv.getSubscriptionId());
    List<String> ids = new ArrayList<>();
    List<MrrMovementKind> kinds = new ArrayList<>();
    for (MrrMovement x : page.autoPagingIterable()) {
      ids.add(x.getId());
      kinds.add(x.getKind());
    }
    assertEquals(Arrays.asList("mrrm_2", "mrrm_1"), ids);
    assertEquals(MrrMovementKind.UNKNOWN, kinds.get(1));

    assertEquals("GET /v1/admin/analytics/subscriptions", server.request(0).method + " " + server.request(0).path);
    assertEquals("interval=month&currency=INR&from=2026-11-01T00%3A00%3A00Z&to=2026-12-31T00%3A00%3A00Z", server.request(0).rawQuery);
    assertEquals("GET /v1/admin/analytics/subscriptions/movements", server.request(1).method + " " + server.request(1).path);
    assertEquals("limit=1&kind=churn&subscription_id=sub_1", server.request(1).rawQuery);
    assertEquals("limit=1&kind=churn&subscription_id=sub_1&starting_after=mrrm_2", server.request(2).rawQuery);
  }

  @Test
  void businessAnalytics() {
    String kpis = "\"payments\":10,\"succeeded\":8,\"failed\":2,\"success_rate\":0.8,\"gross_volume\":800000,"
        + "\"average_order_value\":100000,\"refunds\":1,\"refunded_amount\":50000,\"refund_rate\":0.0625,\"disputes\":1,"
        + "\"disputed_amount\":100000,\"disputes_lost_amount\":100000,\"dispute_rate\":0.125,\"net_volume\":650000,"
        + "\"fees_reported\":16000,\"estimated_fees\":18000,\"customers\":5";
    String row = "\"payments\":4,\"succeeded\":3,\"failed\":1,\"success_rate\":0.75,\"gross_volume\":300000,"
        + "\"failed_amount\":100000,\"average_order_value\":100000,\"payment_share\":0.4,\"volume_share\":0.5";
    server.json(200, "{\"object\":\"analytics_revenue\",\"currency\":\"INR\",\"timezone\":\"Asia/Kolkata\",\"interval\":\"week\","
            + "\"from\":\"2026-11-30T18:30:00.000Z\",\"to\":\"2026-12-07T18:30:00.000Z\",\"current\":{" + kpis + "},"
            + "\"previous\":{" + kpis + "},\"change\":{\"gross_volume\":null,\"net_volume\":0.25,\"succeeded\":null,"
            + "\"average_order_value\":null,\"customers\":null,\"success_rate\":0.8,\"refund_rate\":0.0625,\"dispute_rate\":0.125},"
            + "\"periods\":[{\"start\":\"2026-11-30T18:30:00.000Z\",\"end\":\"2026-12-07T18:30:00.000Z\",\"payments\":10,"
            + "\"succeeded\":8,\"success_rate\":0.8,\"gross_volume\":800000,\"refunded_amount\":50000,"
            + "\"disputes_lost_amount\":100000,\"net_volume\":650000,\"average_order_value\":100000}],\"label\":\"PayMesh records\"}")
        .json(200, "{\"object\":\"analytics_breakdown\",\"dimension\":\"connection\",\"currency\":\"INR\",\"timezone\":\"Asia/Kolkata\","
            + "\"from\":\"2026-11-10T00:00:00.000Z\",\"to\":\"2026-12-10T00:00:00.000Z\","
            + "\"rows\":[{\"key\":\"conn_1\",\"label\":\"Razorpay live\",\"provider\":\"razorpay\"," + row + "}],"
            + "\"other\":{\"key\":\"\"," + row + "},\"label\":\"PayMesh records\"}")
        .json(200, "{\"object\":\"analytics_breakdown\",\"dimension\":\"merchant_tier\",\"rows\":[{\"key\":\"upi\"," + row + "}],"
            + "\"label\":\"x\"}")
        .json(200, "{\"object\":\"analytics_customers\",\"currency\":\"INR\",\"timezone\":\"Asia/Kolkata\","
            + "\"from\":\"2026-11-10T00:00:00.000Z\",\"to\":\"2026-12-10T00:00:00.000Z\",\"paying_customers\":3,\"new_customers\":2,"
            + "\"returning_customers\":1,\"repeat_customers\":1,\"repeat_rate\":0.3333,\"customers_created\":4,"
            + "\"revenue_per_customer\":150000,\"payments_per_customer\":1.5,\"average_lifetime_value\":200000,\"guest_payments\":2,"
            + "\"guest_volume\":40000,\"customer_volume\":450000,\"top_customers\":["
            + "{\"customer_id\":\"cus_1\",\"reference\":\"USR-1\",\"payments\":2,\"gross_volume\":300000,\"lifetime_value\":400000,"
            + "\"first_paid_at\":\"2026-10-01T00:00:00.000Z\",\"last_paid_at\":\"2026-12-09T00:00:00.000Z\"},"
            + "{\"customer_id\":\"cus_2\",\"payments\":1,\"gross_volume\":100000,\"lifetime_value\":100000,"
            + "\"first_paid_at\":\"2026-12-01T00:00:00.000Z\",\"last_paid_at\":\"2026-12-01T00:00:00.000Z\"}],\"label\":\"PayMesh records\"}")
        .json(200, "{\"object\":\"analytics_funnel\",\"from\":\"2026-11-10T00:00:00.000Z\",\"to\":\"2026-12-10T00:00:00.000Z\","
            + "\"checkout\":[{\"step\":\"created\",\"count\":10,\"rate\":1},{\"step\":\"payment_started\",\"count\":6,\"rate\":0.6},"
            + "{\"step\":\"completed\",\"count\":5,\"rate\":0.5}],\"checkout_closed\":3,"
            + "\"payments\":[{\"step\":\"created\",\"count\":20,\"rate\":1},{\"step\":\"reached_provider\",\"count\":18,\"rate\":0.9},"
            + "{\"step\":\"succeeded\",\"count\":15,\"rate\":0.75}],\"failed\":2,\"abandoned\":1,\"pending\":0,\"recovered_by_retry\":2,"
            + "\"payment_links\":[{\"step\":\"created\",\"count\":4,\"rate\":1},{\"step\":\"paid\",\"count\":2,\"rate\":0.5},"
            + "{\"step\":\"completed\",\"count\":1,\"rate\":0.25}],\"label\":\"PayMesh records\"}");

    Map<String, Object> params = new LinkedHashMap<>();
    params.put("interval", "week");
    params.put("currency", "INR");
    params.put("from", "2026-12-01T00:00:00Z");
    params.put("to", "2026-12-08T00:00:00Z");
    AnalyticsRevenue r = client.admin().analytics().revenue(params);
    assertEquals("analytics_revenue", r.getObject());
    assertEquals("week", r.getInterval());
    assertEquals(650000L, r.getCurrent().getNetVolume());
    assertEquals(18000L, r.getPrevious().getEstimatedFees());
    assertEquals(5, r.getCurrent().getCustomers());
    assertNull(r.getChange().getGrossVolume());
    assertNull(r.getChange().getCustomers());
    assertEquals(0.25, r.getChange().getNetVolume());
    assertEquals(0.8, r.getChange().getSuccessRate());
    assertEquals(100000L, r.getPeriods().get(0).getDisputesLostAmount());
    assertEquals("2026-12-07T18:30:00.000Z", r.getPeriods().get(0).getEnd());
    assertEquals("PayMesh records", r.getLabel());

    Map<String, Object> filters = new LinkedHashMap<>();
    filters.put("dimension", AnalyticsBreakdownDimension.CONNECTION.getValue());
    filters.put("currency", "INR");
    filters.put("limit", 1);
    AnalyticsBreakdown b = client.admin().analytics().breakdown(filters);
    assertEquals(AnalyticsBreakdownDimension.CONNECTION, b.getDimension());
    assertEquals("Razorpay live", b.getRows().get(0).getLabel());
    assertEquals("razorpay", b.getRows().get(0).getProvider());
    assertEquals(300000L, b.getRows().get(0).getGrossVolume());
    assertEquals("", b.getOther().getKey());
    assertEquals(0.4, b.getOther().getPaymentShare());
    AnalyticsBreakdown unknown = client.admin().analytics().breakdown(null);
    assertEquals(AnalyticsBreakdownDimension.UNKNOWN, unknown.getDimension());
    assertNull(unknown.getOther());
    assertNull(unknown.getRows().get(0).getLabel());

    Map<String, Object> top = new LinkedHashMap<>();
    top.put("limit", 2);
    AnalyticsCustomers c = client.admin().analytics().customers(top);
    assertEquals(3, c.getPayingCustomers());
    assertEquals(1.5, c.getPaymentsPerCustomer());
    assertEquals(200000L, c.getAverageLifetimeValue());
    assertEquals("USR-1", c.getTopCustomers().get(0).getReference());
    assertEquals(400000L, c.getTopCustomers().get(0).getLifetimeValue());
    assertNull(c.getTopCustomers().get(1).getReference());

    AnalyticsFunnel f = client.admin().analytics().funnel(null);
    assertEquals(3, f.getPayments().size());
    assertEquals("succeeded", f.getPayments().get(2).getStep());
    assertEquals(15, f.getPayments().get(2).getCount());
    assertEquals(0.75, f.getPayments().get(2).getRate());
    assertEquals(2, f.getRecoveredByRetry());
    assertEquals(3, f.getCheckoutClosed());
    assertEquals("paid", f.getPaymentLinks().get(1).getStep());

    assertEquals("GET /v1/admin/analytics/revenue", server.request(0).method + " " + server.request(0).path);
    assertEquals("interval=week&currency=INR&from=2026-12-01T00%3A00%3A00Z&to=2026-12-08T00%3A00%3A00Z", server.request(0).rawQuery);
    assertEquals("GET /v1/admin/analytics/breakdown", server.request(1).method + " " + server.request(1).path);
    assertEquals("dimension=connection&currency=INR&limit=1", server.request(1).rawQuery);
    assertEquals("GET /v1/admin/analytics/breakdown", server.request(2).method + " " + server.request(2).path);
    assertEquals("GET /v1/admin/analytics/customers", server.request(3).method + " " + server.request(3).path);
    assertEquals("limit=2", server.request(3).rawQuery);
    assertEquals("GET /v1/admin/analytics/funnel", server.request(4).method + " " + server.request(4).path);
    assertNull(server.request(4).header("Idempotency-Key"));
  }

  @Test
  void customerPortalSessions() {
    server.json(201, "{\"id\":\"cps_1\",\"object\":\"customer_portal_session\",\"customer_id\":\"cus_1\","
            + "\"url\":\"https://pay.example/portal/cps_1?token=tok\",\"return_url\":\"https://shop.example/account\","
            + "\"expires_at\":\"2026-12-10T01:00:00.000Z\",\"revoked_at\":null,\"livemode\":false,"
            + "\"created_at\":\"2026-12-10T00:00:00.000Z\"}")
        .json(200, "{\"id\":\"cps_1\",\"object\":\"customer_portal_session\",\"customer_id\":\"cus_1\","
            + "\"expires_at\":\"2026-12-10T01:00:00.000Z\",\"revoked_at\":\"2026-12-10T00:05:00.000Z\",\"livemode\":false,"
            + "\"created_at\":\"2026-12-10T00:00:00.000Z\"}");
    CustomerPortalSession s = client.customerPortalSessions().create(CustomerPortalSessionCreateParams.builder()
        .customer("cus_1").returnUrl("https://shop.example/account").expiresIn(86400).build());
    assertEquals("cps_1", s.getId());
    assertEquals("cus_1", s.getCustomerId());
    assertEquals("https://pay.example/portal/cps_1?token=tok", s.getUrl());
    assertEquals("https://shop.example/account", s.getReturnUrl());
    assertEquals("2026-12-10T01:00:00.000Z", s.getExpiresAt());
    assertNull(s.getRevokedAt());
    assertFalse(s.isLivemode());
    CustomerPortalSession e = client.customerPortalSessions().expire("cps_1");
    assertNull(e.getUrl());
    assertEquals("2026-12-10T00:05:00.000Z", e.getRevokedAt());

    assertEquals("POST /v1/customer_portal/sessions", server.request(0).method + " " + server.request(0).path);
    assertEquals("{\"customer\":\"cus_1\",\"return_url\":\"https://shop.example/account\",\"expires_in\":86400}",
        server.request(0).body);
    assertTrue(server.request(0).header("Idempotency-Key") != null);
    assertEquals("POST /v1/customer_portal/sessions/cps_1/expire", server.request(1).method + " " + server.request(1).path);
    assertEquals("{}", server.request(1).body);
    assertThrows(IllegalArgumentException.class, () -> CustomerPortalSessionCreateParams.builder().expiresIn(3600).build());
  }

  @Test
  void customerPortalSessionListAndDetails() {
    server.json(201, "{\"id\":\"cps_2\",\"object\":\"customer_portal_session\",\"customer_id\":\"cus_1\","
            + "\"status\":\"open\",\"allow_details_update\":true,\"last_used_at\":null}")
        .json(200, "{\"object\":\"list\",\"has_more\":false,\"data\":[{\"id\":\"cps_2\","
            + "\"object\":\"customer_portal_session\",\"customer_id\":\"cus_1\",\"status\":\"open\","
            + "\"allow_details_update\":true,\"last_used_at\":\"2026-12-10T00:01:00.000Z\"}]}");
    CustomerPortalSession s = client.customerPortalSessions().create(CustomerPortalSessionCreateParams.builder()
        .customer("cus_1").allowDetailsUpdate(true).build());
    assertTrue(s.isAllowDetailsUpdate());
    Map<String, Object> params = new LinkedHashMap<>();
    params.put("customer", "cus_1");
    params.put("status", "open");
    PagedList<CustomerPortalSession> page = client.customerPortalSessions().list(params);
    assertEquals("open", page.getData().get(0).getStatus());
    assertEquals("2026-12-10T00:01:00.000Z", page.getData().get(0).getLastUsedAt());
    assertEquals("{\"customer\":\"cus_1\",\"allow_details_update\":true}", server.request(0).body);
    assertEquals("GET /v1/customer_portal/sessions", server.request(1).method + " " + server.request(1).path);
    assertEquals("customer=cus_1&status=open", server.request(1).rawQuery);
  }

  @Test
  void customerDataExport() {
    server.json(201, "{\"id\":\"exp_1\",\"object\":\"export\",\"objects\":[\"customer_data\"],\"format\":\"json\","
        + "\"from\":\"1970-01-01T00:00:00.000Z\",\"to\":\"2026-12-10T00:00:00.000Z\",\"status\":\"queued\","
        + "\"pii_included\":true,\"filters\":{\"customer_id\":\"cus_1\"},\"livemode\":false,"
        + "\"created_at\":\"2026-12-10T00:00:00.000Z\"}");
    PayMeshObject e = client.customers().exportData("cus_1");
    assertEquals("exp_1", e.getId());
    assertEquals("customer_data", e.get("objects").get(0).asText());
    assertEquals("json", e.get("format").asText());
    assertEquals("queued", e.get("status").asText());
    assertEquals("cus_1", e.get("filters").get("customer_id").asText());
    assertTrue(e.get("pii_included").asBoolean());
    assertEquals("POST /v1/customers/cus_1/data_export", server.request(0).method + " " + server.request(0).path);
    assertEquals("{}", server.request(0).body);
    assertTrue(server.request(0).header("Idempotency-Key") != null);
  }

  @Test
  void messageEndpointsAndCustomerMessages() {
    String endpoint = "{\"id\":\"mep_1\",\"object\":\"message_endpoint\",\"channel\":\"sms\",\"target\":\"sms.shop.example\","
        + "\"kinds\":[\"payment_link\",\"receipt\"],\"status\":\"active\",\"last_sent_at\":null,\"last_error\":null,"
        + "\"last_error_at\":null,\"livemode\":false,\"created_at\":\"2026-12-10T00:00:00.000Z\"";
    server.json(201, endpoint + ",\"secret\":\"whsec_abc\"}")
        .json(200, "{\"object\":\"list\",\"data\":[" + endpoint + "}],\"has_more\":false,\"next_cursor\":null}")
        .json(200, endpoint.replace("\"active\"", "\"paused\"") + "}")
        .json(200, "{\"object\":\"message_endpoint_test\",\"message_id\":\"msg_9\",\"delivered\":false,\"error\":\"HTTP 500\"}")
        .json(200, endpoint + ",\"deleted\":true}")
        .json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"msg_2\",\"object\":\"customer_message\",\"endpoint_id\":\"mep_1\","
            + "\"channel\":\"sms\",\"kind\":\"receipt\",\"object_type\":\"payment\",\"object_id\":\"pay_1\",\"to\":\"+91******0000\","
            + "\"status\":\"failed\",\"attempts\":12,\"last_error\":\"HTTP 500\",\"livemode\":false,"
            + "\"created_at\":\"2026-12-10T00:00:00.000Z\",\"sent_at\":null}],\"has_more\":true,\"next_cursor\":\"msg_2\"}")
        .json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"msg_1\",\"object\":\"customer_message\",\"status\":\"failed\"}],"
            + "\"has_more\":false,\"next_cursor\":null}");

    Map<String, Object> create = new LinkedHashMap<>();
    create.put("url", "https://sms.shop.example/paymesh");
    create.put("channel", "sms");
    create.put("kinds", Arrays.asList("payment_link", "receipt"));
    MessageEndpoint e = client.admin().messageEndpoints().create(create);
    assertEquals("mep_1", e.getId());
    assertEquals("whsec_abc", e.getSecret());
    assertEquals(Arrays.asList("payment_link", "receipt"), e.getKinds());
    assertEquals("sms.shop.example", e.getTarget());
    assertNull(e.getLastSentAt());

    PagedList<MessageEndpoint> endpoints = client.admin().messageEndpoints().list();
    assertNull(endpoints.getData().get(0).getSecret());
    assertEquals("sms", endpoints.getData().get(0).getChannel());

    Map<String, Object> update = new LinkedHashMap<>();
    update.put("status", "paused");
    assertEquals("paused", client.admin().messageEndpoints().update("mep_1", update).getStatus());

    MessageEndpointTest t = client.admin().messageEndpoints().test("mep_1", "+919800000000");
    assertEquals("msg_9", t.getMessageId());
    assertFalse(t.isDelivered());
    assertEquals("HTTP 500", t.getError());

    assertTrue(client.admin().messageEndpoints().delete("mep_1").isDeleted());

    Map<String, Object> filters = new LinkedHashMap<>();
    filters.put("status", "failed");
    filters.put("limit", 1);
    PagedList<CustomerMessage> page = client.admin().customerMessages().list(filters);
    CustomerMessage m = page.getData().get(0);
    assertEquals("+91******0000", m.getTo());
    assertEquals(12, m.getAttempts());
    assertEquals("pay_1", m.getObjectId());
    assertNull(m.getSentAt());
    List<String> ids = new ArrayList<>();
    for (CustomerMessage x : page.autoPagingIterable()) {
      ids.add(x.getId());
    }
    assertEquals(Arrays.asList("msg_2", "msg_1"), ids);

    assertEquals("POST /v1/admin/message_endpoints", server.request(0).method + " " + server.request(0).path);
    assertEquals("{\"url\":\"https://sms.shop.example/paymesh\",\"channel\":\"sms\",\"kinds\":[\"payment_link\",\"receipt\"]}",
        server.request(0).body);
    assertEquals("GET /v1/admin/message_endpoints", server.request(1).method + " " + server.request(1).path);
    assertEquals("PATCH /v1/admin/message_endpoints/mep_1", server.request(2).method + " " + server.request(2).path);
    assertEquals("{\"status\":\"paused\"}", server.request(2).body);
    assertEquals("POST /v1/admin/message_endpoints/mep_1/test", server.request(3).method + " " + server.request(3).path);
    assertEquals("{\"to\":\"+919800000000\"}", server.request(3).body);
    assertEquals("DELETE /v1/admin/message_endpoints/mep_1", server.request(4).method + " " + server.request(4).path);
    assertEquals("GET /v1/admin/customer_messages", server.request(5).method + " " + server.request(5).path);
    assertEquals("status=failed&limit=1", server.request(5).rawQuery);
    assertEquals("status=failed&limit=1&starting_after=msg_2", server.request(6).rawQuery);
  }

  @Test
  void subresourceAndAdminPaths() throws Exception {
    for (int i = 0; i < 6; i++) {
      server.json(200, "{\"id\":\"x\"}");
    }
    Refund r = client.payments().createRefund("pay_01", RefundCreateParams.builder().amount(100L).build());
    assertEquals("x", r.getId());
    client.customers().deletePaymentMethod("cus_1", "pmt_1");
    Map<String, Object> override = new LinkedHashMap<>();
    override.put("method", "upi");
    override.put("state", "forced_open");
    client.admin().connections().overrideHealth("conn_1", override);
    PayMeshObject clock = client.admin().sandbox().advanceClock(java.util.Collections.singletonMap("duration", "10m"));
    assertEquals("x", clock.getId());
    client.checkoutSessions().expire("cs_1");
    client.admin().files().create("a,b\n1,2\n".getBytes(java.nio.charset.StandardCharsets.UTF_8), "settlement.csv", "reconciliation", "text/csv");

    List<String> seen = new ArrayList<>();
    for (TestServer.Recorded rec : server.requests) {
      seen.add(rec.method + " " + rec.path);
    }
    assertEquals(Arrays.asList(
        "POST /v1/payments/pay_01/refunds",
        "DELETE /v1/customers/cus_1/payment_methods/pmt_1",
        "POST /v1/admin/connections/conn_1/health/override",
        "POST /v1/admin/sandbox/clock/advance",
        "POST /v1/checkout/sessions/cs_1/expire",
        "POST /v1/admin/files"), seen);
    assertEquals("{}", server.request(4).body);
    assertTrue(server.request(1).header("Idempotency-Key") != null);
    assertTrue(server.request(5).header("Content-Type").startsWith("multipart/form-data; boundary="));
    assertTrue(server.request(5).body.contains("filename=\"settlement.csv\""));
    assertTrue(server.request(5).body.contains("a,b\n1,2\n"));
  }

  @Test
  void validatesBuilderAndParams() {
    assertThrows(IllegalArgumentException.class, () -> PayMeshClient.builder().apiKey("pk_test_1").build());
    assertThrows(IllegalArgumentException.class, () -> PayMeshClient.builder().build());
    assertThrows(IllegalArgumentException.class, () -> PaymentCreateParams.builder().currency("INR").orderId("o").build());
  }

  @Test
  void refusesPlainHttpForRemoteHosts() {
    for (String url : new String[] {"http://payments.example.com", "http://10.0.0.5:8080/v1", "ftp://x", "payments.example.com"}) {
      assertThrows(IllegalArgumentException.class, () -> PayMeshClient.builder().apiKey("sk_test_123").baseUrl(url).build(), url);
    }
    for (String url : new String[] {"http://localhost:8080", "http://127.0.0.1:9", "http://[::1]:8080", "https://payments.example.com"}) {
      PayMeshClient.builder().apiKey("sk_test_123").baseUrl(url).build();
    }
    PayMeshClient.builder().apiKey("sk_test_123").baseUrl("http://payments.internal").allowInsecureHttp(true).build();
  }

  @Test
  void rejectsDotAndEmptyIdsInPaths() {
    for (String id : new String[] {"", ".", ".."}) {
      assertThrows(IllegalArgumentException.class, () -> client.payments().retrieve(id), id);
      assertThrows(IllegalArgumentException.class, () -> client.subscriptions().retryCharge("sub_1", id), id);
    }
    assertEquals(0, server.requests.size());
  }

  @Test
  void subscriptionMandateChange() {
    server.json(200, "{\"id\":\"sub_1\",\"object\":\"subscription\",\"mandate_id\":\"mdt_1\",\"pending_mandate\":{\"id\":\"mdt_2\","
            + "\"approve_by\":\"2027-01-07T00:00:00Z\",\"checkout_url\":\"https://checkout.example/cs_2\"}}")
        .json(200, "{\"id\":\"sub_1\",\"object\":\"subscription\",\"mandate_id\":\"mdt_1\"}");
    Map<String, Object> change = new LinkedHashMap<>();
    change.put("method", Map.of("type", "upi"));
    change.put("max_amount", 50000);
    Subscription s = client.subscriptions().changeMandate("sub_1", change);
    assertEquals("mdt_2", s.getPendingMandate().getId());
    assertEquals("2027-01-07T00:00:00Z", s.getPendingMandate().getApproveBy());
    assertEquals("https://checkout.example/cs_2", s.getPendingMandate().getCheckoutUrl());
    assertNull(client.subscriptions().cancelMandateChange("sub_1").getPendingMandate());

    assertEquals("POST /v1/subscriptions/sub_1/mandate_change", server.request(0).method + " " + server.request(0).path);
    assertEquals("{\"method\":{\"type\":\"upi\"},\"max_amount\":50000}", server.request(0).body);
    assertTrue(server.request(0).header("Idempotency-Key") != null);
    assertEquals("POST /v1/subscriptions/sub_1/mandate_change/cancel", server.request(1).method + " " + server.request(1).path);
  }

  // ---------------------------------------------------------------- retry policy (spec 13.1 #3, #4)

  @ParameterizedTest(name = "{0} {2} -> {3} attempts, {4}")
  @CsvSource({
    "500, api_error, internal_error, 3, ApiException",
    "502, provider_error, provider_unavailable, 3, ApiException",
    "503, api_error, service_unavailable, 3, ApiException",
    "504, provider_error, provider_timeout, 3, ApiException",
    "429, rate_limit_error, rate_limited, 3, RateLimitException",
    "409, invalid_request_error, idempotency_request_in_progress, 3, IdempotencyException",
    "400, invalid_request_error, amount_invalid, 1, InvalidRequestException",
    "400, invalid_request_error, idempotency_key_required, 1, IdempotencyException",
    "401, authentication_error, authentication_failed, 1, AuthenticationException",
    "402, payment_error, risk_blocked, 1, PaymentException",
    "403, permission_error, permission_denied, 1, PermissionException",
    "404, invalid_request_error, resource_missing, 1, InvalidRequestException",
    "409, invalid_request_error, state_transition_invalid, 1, InvalidRequestException",
    "409, invalid_request_error, order_id_duplicate, 1, InvalidRequestException",
    "413, invalid_request_error, payload_too_large, 1, InvalidRequestException",
    "422, invalid_request_error, idempotency_key_reused, 1, IdempotencyException",
    "422, invalid_request_error, routing_no_eligible_provider, 1, InvalidRequestException",
  })
  void retriesOnlyConnectionErrorsInProgress429And5xx(int status, String type, String code, int attempts, String exception) {
    for (int i = 0; i < 3; i++) {
      server.error(status, type, code);
    }
    PayMeshException e = assertThrows(PayMeshException.class, () -> client.payments().create(upiParams()));
    assertEquals(exception, e.getClass().getSimpleName());
    assertEquals(code, e.getCode());
    assertEquals(status, e.getStatusCode());
    assertEquals(attempts, server.requests.size(), "max 2 retries; 4xx validation never retried");
    assertEquals(attempts - 1, sleeps.size());
    String key = server.request(0).header("Idempotency-Key");
    assertTrue(UUID_V4.matcher(key).matches(), key);
    for (TestServer.Recorded r : server.requests) {
      assertEquals(key, r.header("Idempotency-Key"));
      assertEquals(server.request(0).body, r.body, "byte-identical body on every attempt");
    }
  }

  @Test
  void getRequestsAreRetriedWithoutAnIdempotencyKey() {
    server.error(503, "api_error", "service_unavailable").json(200, PAYMENT);
    client.payments().retrieve("pay_01");
    assertEquals(2, server.requests.size());
    assertNull(server.request(0).header("Idempotency-Key"));
    assertNull(server.request(1).header("Idempotency-Key"));
  }

  @Test
  void perRequestMaxRetriesOverridesTheClient() {
    for (int i = 0; i < 4; i++) {
      server.error(503, "api_error", "service_unavailable");
    }
    assertThrows(ApiException.class, () -> client.payments().retrieve("pay_01", RequestOptions.builder().maxRetries(1).build()));
    assertEquals(2, server.requests.size());
    assertThrows(ApiException.class, () -> client.payments().retrieve("pay_01", RequestOptions.builder().maxRetries(0).build()));
    assertEquals(3, server.requests.size());
    assertThrows(IllegalArgumentException.class, () -> RequestOptions.builder().maxRetries(-1));
  }

  @Test
  void ignoresRetryAfterAboveSixtySecondsAndFallsBackToBackoff() {
    server.error(503, "api_error", "service_unavailable", "Retry-After", "3600").json(200, PAYMENT);
    client.payments().retrieve("pay_01");
    assertEquals(1, sleeps.size());
    assertTrue(sleeps.get(0).toMillis() < 500, sleeps.toString());
  }

  @Test
  void nonJsonErrorBodiesAreRetriedAndRaisedAsApiException() {
    for (int i = 0; i < 3; i++) {
      server.reply(502, "text/html", "<html>Bad gateway</html>", 0);
    }
    ApiException e = assertThrows(ApiException.class, () -> client.payments().retrieve("pay_01"));
    assertEquals(502, e.getStatusCode());
    assertNull(e.getCode());
    assertTrue(e.isRetryable());
    assertTrue(e.getMessage().contains("502"), e.getMessage());
    assertEquals(3, server.requests.size());
  }

  @Test
  void nonJsonSuccessBodyIsAnErrorNotAnEmptyObject() {
    server.reply(200, "text/html", "<html>captive portal</html>", 0);
    ApiException e = assertThrows(ApiException.class, () -> client.payments().retrieve("pay_01"));
    assertEquals("invalid_response", e.getCode());
    assertEquals(200, e.getStatusCode());
    assertEquals("req_hdr", e.getRequestId());
    assertEquals(1, server.requests.size());
  }

  // ---------------------------------------------------------------- timeouts (spec 13.1 #5)

  @Test
  void defaultTimeoutsAreTenSecondsForReadsAndThirtyForWrites() {
    RecordingHttpClient http = new RecordingHttpClient();
    PayMeshClient c = PayMeshClient.builder().apiKey("sk_test_123").baseUrl(server.url()).httpClient(http).build();
    server.json(200, PAYMENT).json(201, PAYMENT).json(200, "{\"id\":\"pmt_1\"}").json(200, PAYMENT);
    c.payments().retrieve("pay_01");
    c.payments().create(upiParams());
    c.customers().deletePaymentMethod("cus_1", "pmt_1");
    c.payments().retrieve("pay_01", RequestOptions.builder().timeout(Duration.ofSeconds(5)).build());
    assertEquals(Duration.ofSeconds(10), http.requests.get(0).timeout().orElseThrow());
    assertEquals(Duration.ofSeconds(30), http.requests.get(1).timeout().orElseThrow());
    assertEquals(Duration.ofSeconds(30), http.requests.get(2).timeout().orElseThrow());
    assertEquals(Duration.ofSeconds(5), http.requests.get(3).timeout().orElseThrow());

    RecordingHttpClient http2 = new RecordingHttpClient();
    PayMeshClient custom = PayMeshClient.builder().apiKey("sk_test_123").baseUrl(server.url()).httpClient(http2)
        .readTimeout(Duration.ofSeconds(2)).writeTimeout(Duration.ofSeconds(3)).build();
    server.json(200, PAYMENT).json(201, PAYMENT);
    custom.payments().retrieve("pay_01");
    custom.payments().create(upiParams());
    assertEquals(Duration.ofSeconds(2), http2.requests.get(0).timeout().orElseThrow());
    assertEquals(Duration.ofSeconds(3), http2.requests.get(1).timeout().orElseThrow());
    assertThrows(IllegalArgumentException.class, () -> PayMeshClient.builder().readTimeout(Duration.ZERO));
    assertThrows(IllegalArgumentException.class, () -> RequestOptions.builder().timeout(Duration.ofSeconds(-1)));
  }

  @Test
  void timeoutIsAConnectionErrorRetriedWithTheSameKey() {
    PayMeshClient c = PayMeshClient.builder().apiKey("sk_test_123").baseUrl(server.url())
        .writeTimeout(Duration.ofMillis(200)).maxRetries(1).sleeper(sleeps::add).build();
    server.delayed(3000, 201, PAYMENT).delayed(3000, 201, PAYMENT);
    long start = System.nanoTime();
    ConnectionException e = assertThrows(ConnectionException.class, () -> c.payments().create(upiParams()));
    long elapsedMs = (System.nanoTime() - start) / 1_000_000;
    assertTrue(elapsedMs < 2500, "timeout not applied: " + elapsedMs + " ms");
    assertInstanceOf(HttpTimeoutException.class, e.getCause());
    assertTrue(e.isRetryable());
    assertEquals("connection_error", e.getCode());
    assertTrue(e.getMessage().contains("timed out"), e.getMessage());
    assertEquals(2, server.requests.size());
    assertEquals(server.request(0).header("Idempotency-Key"), server.request(1).header("Idempotency-Key"));
    assertEquals(1, sleeps.size());
  }

  @Test
  void timeoutCoversAResponseBodyThatStallsAfterTheHeaders() {
    PayMeshClient c = PayMeshClient.builder().apiKey("sk_test_123").baseUrl(server.url())
        .readTimeout(Duration.ofMillis(300)).maxRetries(0).build();
    server.stallBody(5000, 200, PAYMENT);
    long start = System.nanoTime();
    ConnectionException e = assertThrows(ConnectionException.class, () -> c.payments().retrieve("pay_01"));
    long elapsedMs = (System.nanoTime() - start) / 1_000_000;
    assertTrue(elapsedMs < 3000, "stalled body not bounded by the timeout: " + elapsedMs + " ms");
    assertInstanceOf(HttpTimeoutException.class, e.getCause());
  }

  @Test
  void perRequestTimeoutOverridesTheClientDefault() {
    PayMeshClient c = PayMeshClient.builder().apiKey("sk_test_123").baseUrl(server.url())
        .readTimeout(Duration.ofMillis(100)).maxRetries(0).build();
    server.delayed(400, 200, PAYMENT);
    Payment p = c.payments().retrieve("pay_01", RequestOptions.builder().timeout(Duration.ofSeconds(5)).build());
    assertEquals("pay_01", p.getId());
  }

  // ---------------------------------------------------------------- base URL, tenant, errors

  @Test
  void acceptsATrailingV1InTheBaseUrl() {
    PayMeshClient c = PayMeshClient.builder().apiKey("sk_test_123").baseUrl(server.url() + "/v1/").build();
    server.json(200, PAYMENT);
    c.payments().retrieve("pay_01");
    assertEquals("/v1/payments/pay_01", server.request(0).path);
  }

  @Test
  void sendsPayMeshTenantFromTheClientOrTheRequest() {
    PayMeshClient platform = PayMeshClient.builder().apiKey("sk_test_123").baseUrl(server.url()).tenant("ten_default").build();
    server.json(200, PAYMENT).json(200, PAYMENT);
    platform.payments().retrieve("pay_01");
    platform.payments().retrieve("pay_01", RequestOptions.builder().tenant("ten_other").build());
    assertEquals("ten_default", server.request(0).header("PayMesh-Tenant"));
    assertEquals("ten_other", server.request(1).header("PayMesh-Tenant"));
  }

  @Test
  void errorsExposeEnvelopeFieldsAndDeriveRetryable() {
    PayMeshClient noRetry = PayMeshClient.builder().apiKey("sk_test_123").baseUrl(server.url()).maxRetries(0).build();
    server.json(422, "{\"error\":{\"type\":\"invalid_request_error\",\"code\":\"routing_no_eligible_provider\",\"message\":\"no provider\","
        + "\"param\":\"payment_method\",\"request_id\":\"req_body\",\"provider\":{\"code\":\"x\",\"connection_id\":\"conn_1\","
        + "\"provider_code\":\"razorpay\"},\"details\":{\"exclusions\":[{\"connection_id\":\"conn_1\"}]}}}");
    InvalidRequestException e = assertThrows(InvalidRequestException.class, () -> noRetry.payments().create(upiParams()));
    assertEquals("payment_method", e.getParam());
    assertEquals("req_body", e.getRequestId(), "the body's request_id wins over the header");
    assertFalse(e.isRetryable());
    assertEquals("razorpay", e.getProvider().get("provider_code").asText());
    assertEquals("conn_1", e.getDetails().at("/exclusions/0/connection_id").asText());

    server.json(503, "{\"error\":{\"type\":\"api_error\",\"code\":\"service_unavailable\"}}");
    assertTrue(assertThrows(ApiException.class, () -> noRetry.payments().retrieve("pay_01")).isRetryable());
    server.json(500, "{\"error\":{\"type\":\"api_error\",\"code\":\"internal_error\",\"retryable\":false}}");
    assertFalse(assertThrows(ApiException.class, () -> noRetry.payments().retrieve("pay_01")).isRetryable());
  }

  @Test
  void apiKeyUpdateSendsNullToRemoveTheLimit() {
    String key = "{\"id\":\"key_1\",\"object\":\"api_key\",\"daily_refund_limit\":null}";
    server.json(200, key).json(200, key);
    Map<String, Object> remove = new LinkedHashMap<>();
    remove.put("name", "Support");
    remove.put("daily_refund_limit", null);
    remove.put("ip_allowlist", Arrays.asList());
    assertEquals("key_1", client.admin().apiKeys().update("key_1", remove).getId());
    assertTrue(remove.containsKey("daily_refund_limit") && remove.get("daily_refund_limit") == null); // caller's map unchanged
    client.admin().apiKeys().update("key_1", Map.of("daily_refund_limit", 5000));
    assertEquals("PATCH /v1/admin/api_keys/key_1", server.request(0).method + " " + server.request(0).path);
    assertEquals("{\"name\":\"Support\",\"daily_refund_limit\":null,\"ip_allowlist\":[]}", server.request(0).body);
    assertEquals("{\"daily_refund_limit\":5000}", server.request(1).body);
  }
}

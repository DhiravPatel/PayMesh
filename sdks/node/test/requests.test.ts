import { describe, expect, it } from "vitest";
import PayMesh, { DEFAULT_API_VERSION, PayMeshError, VERSION } from "../src/index.js";
import { UUID_V4, client, payment } from "./helpers.js";

describe("request building", () => {
  it("creates a payment like spec 13.3.1 with all standard headers", async () => {
    const { paymesh, calls } = client([{ status: 201, body: payment, headers: { "PayMesh-Request-Id": "req_1" } }]);
    const p = await paymesh.payments.create({
      amount: 250000,
      currency: "INR",
      order_id: "order_12345",
      payment_method: { type: "upi", upi: { flow: "intent" } },
      customer: { name: "Customer", email: "customer@example.com" },
      return_url: "https://merchant.example/payment-result",
    });
    expect(p.status).toBe("requires_customer_action");
    expect(p.next_action?.upi_intent?.intent_url).toBe("upi://pay?pa=x");
    expect(p.lastResponse.requestId).toBe("req_1");
    expect(p.lastResponse.attempts).toBe(1);
    expect(Object.keys(p)).not.toContain("lastResponse");

    const c = calls[0]!;
    expect(c.method).toBe("POST");
    expect(c.url.toString()).toBe("http://paymesh.test/v1/payments");
    expect(c.headers["authorization"]).toBe("Bearer sk_test_123");
    expect(c.headers["user-agent"]).toBe(`paymesh-node/${VERSION}`);
    expect(c.headers["paymesh-client"]).toBe(`node/${VERSION}`);
    expect(c.headers["paymesh-version"]).toBe(DEFAULT_API_VERSION);
    expect(DEFAULT_API_VERSION).toBe("2026-12-01");
    expect(c.headers["content-type"]).toBe("application/json");
    expect(c.headers["idempotency-key"]).toMatch(UUID_V4);
    expect(p.lastResponse.idempotencyKey).toBe(c.headers["idempotency-key"]);
    expect(JSON.parse(c.body!)).toMatchObject({ amount: 250000, order_id: "order_12345" });
  });

  it("strips a trailing /v1 and slash from baseUrl and defaults to localhost:8080", () => {
    expect(new PayMesh("sk_test_x", { baseUrl: "https://api.example/v1/" }).baseUrl).toBe("https://api.example");
    expect(new PayMesh("sk_test_x").baseUrl).toBe("http://localhost:8080");
  });

  it("requires an API key", () => {
    expect(() => new PayMesh("")).toThrow(/API key/);
  });

  it("GET requests carry no Idempotency-Key and no body", async () => {
    const { paymesh, calls } = client([{ status: 200, body: payment }]);
    await paymesh.payments.retrieve("pay_01", { expand: ["attempts", "refunds"] });
    const c = calls[0]!;
    expect(c.method).toBe("GET");
    expect(c.headers["idempotency-key"]).toBeUndefined();
    expect(c.headers["content-type"]).toBeUndefined();
    expect(c.body).toBeUndefined();
    expect(c.url.pathname).toBe("/v1/payments/pay_01");
    expect(c.url.searchParams.getAll("expand[]")).toEqual(["attempts", "refunds"]);
  });

  it("honours a caller-supplied idempotency key and per-request options", async () => {
    const { paymesh, calls } = client([{ status: 201, body: payment }], { tenant: "ten_default" });
    await paymesh.payments.create(
      { amount: 1, currency: "INR", order_id: "o" },
      {
        idempotencyKey: "order_12345-attempt-1",
        apiVersion: "2027-01-01",
        tenant: "ten_sub",
        headers: { "X-Request-Id": "abc" },
      },
    );
    const h = calls[0]!.headers;
    expect(h["idempotency-key"]).toBe("order_12345-attempt-1");
    expect(h["paymesh-version"]).toBe("2027-01-01");
    expect(h["paymesh-tenant"]).toBe("ten_sub");
    expect(h["x-request-id"]).toBe("abc");
  });

  it("client-level apiVersion, tenant and headers apply to every call", async () => {
    const { paymesh, calls } = client([{ status: 200, body: payment }], {
      apiVersion: "2026-06-01",
      tenant: "ten_a",
      headers: { "X-Extra": "1" },
    });
    await paymesh.payments.retrieve("pay_01");
    const h = calls[0]!.headers;
    expect(h["paymesh-version"]).toBe("2026-06-01");
    expect(h["paymesh-tenant"]).toBe("ten_a");
    expect(h["x-extra"]).toBe("1");
  });

  it("each mutating call gets a fresh idempotency key", async () => {
    const { paymesh, calls } = client([{ status: 201, body: payment }]);
    await paymesh.payments.capture("pay_01");
    await paymesh.payments.capture("pay_01");
    const [a, b] = calls.map((c) => c.headers["idempotency-key"]);
    expect(a).toMatch(UUID_V4);
    expect(b).toMatch(UUID_V4);
    expect(a).not.toBe(b);
  });

  it("POST without params sends {}; DELETE sends no body; PATCH/DELETE carry Idempotency-Key", async () => {
    const { paymesh, calls } = client([{ status: 200, body: { id: "x" } }]);
    await paymesh.payments.sync("pay_01");
    await paymesh.customers.update("cus_1", { name: "N" });
    await paymesh.customers.delete("cus_1");
    expect(calls[0]!.body).toBe("{}");
    expect(calls[1]!.method).toBe("PATCH");
    expect(calls[1]!.headers["idempotency-key"]).toMatch(UUID_V4);
    expect(calls[2]!.method).toBe("DELETE");
    expect(calls[2]!.body).toBeUndefined();
    expect(calls[2]!.headers["idempotency-key"]).toMatch(UUID_V4);
  });

  it("encodes nested filters and booleans in list queries", async () => {
    const { paymesh, calls } = client([{ status: 200, body: { object: "list", data: [], has_more: false, next_cursor: null } }]);
    await paymesh.payments.list({
      limit: 50,
      status: "succeeded",
      created: { gte: "2026-12-01T00:00:00Z", lt: "2026-12-02T00:00:00Z" },
      outcome_uncertain: false,
    });
    const q = calls[0]!.url.searchParams;
    expect(q.get("limit")).toBe("50");
    expect(q.get("status")).toBe("succeeded");
    expect(q.get("created[gte]")).toBe("2026-12-01T00:00:00Z");
    expect(q.get("created[lt]")).toBe("2026-12-02T00:00:00Z");
    expect(q.get("outcome_uncertain")).toBe("false");
  });

  it("filters payment links by status, reference, accept_partial and created", async () => {
    const { paymesh, calls } = client([{ status: 200, body: { object: "list", data: [], has_more: false, next_cursor: null } }]);
    await paymesh.paymentLinks.list({
      status: "completed",
      reference: "INV-1042",
      accept_partial: true,
      created: { gte: "2026-12-01T00:00:00Z", lt: "2026-12-02T00:00:00Z" },
    });
    const c = calls[0]!;
    expect(c.method).toBe("GET");
    expect(c.url.pathname).toBe("/v1/payment_links");
    const q = c.url.searchParams;
    expect(q.get("status")).toBe("completed");
    expect(q.get("reference")).toBe("INV-1042");
    expect(q.get("accept_partial")).toBe("true");
    expect(q.get("created[gte]")).toBe("2026-12-01T00:00:00Z");
    expect(q.get("created[lt]")).toBe("2026-12-02T00:00:00Z");
  });

  it("escapes IDs in paths and rejects empty IDs", async () => {
    const { paymesh, calls } = client([{ status: 200, body: payment }]);
    await paymesh.payments.retrieve("pay/../x");
    expect(calls[0]!.url.pathname).toBe("/v1/payments/pay%2F..%2Fx");
    expect(() => paymesh.payments.retrieve("")).toThrow(TypeError);
    for (const id of [".", ".."]) {
      expect(() => paymesh.payments.retrieve(id)).toThrow(TypeError);
      expect(() => paymesh.refunds.cancel(id)).toThrow(TypeError);
      expect(() => paymesh.subscriptions.retryCharge("sub_1", id)).toThrow(TypeError);
    }
    expect(calls).toHaveLength(1);
  });

  it("refuses plain http for a remote host unless allowInsecureHttp is set", () => {
    for (const baseUrl of ["http://payments.example.com", "http://10.0.0.5:8080/v1", "ftp://x", "payments.example.com"]) {
      expect(() => new PayMesh("sk_test_x", { baseUrl })).toThrow(PayMeshError);
    }
    for (const baseUrl of ["http://localhost:8080", "http://127.0.0.1:9", "http://[::1]:8080", "https://payments.example.com"]) {
      expect(new PayMesh("sk_test_x", { baseUrl }).baseUrl).toBe(baseUrl);
    }
    expect(new PayMesh("sk_test_x", { baseUrl: "http://payments.internal", allowInsecureHttp: true }).baseUrl).toBe("http://payments.internal");
  });

  it("uses 10 s timeouts for reads and 30 s for writes by default", () => {
    const p = new PayMesh("sk_test_x");
    expect(p.readTimeout).toBe(10_000);
    expect(p.writeTimeout).toBe(30_000);
    expect(p.maxRetries).toBe(2);
  });

  it("tolerates unknown enum values and unknown fields", async () => {
    const { paymesh } = client([{ status: 200, body: { ...payment, status: "brand_new_status", new_field: 1 } }]);
    const p = await paymesh.payments.retrieve("pay_01");
    expect(p.status).toBe("brand_new_status");
    expect((p as unknown as Record<string, unknown>).new_field).toBe(1);
  });

  it("exposes the idempotent-replay flag", async () => {
    const { paymesh } = client([{ status: 201, body: payment, headers: { "PayMesh-Idempotent-Replayed": "true" } }]);
    const p = await paymesh.payments.create({ amount: 1, currency: "INR", order_id: "o" });
    expect(p.lastResponse.idempotentReplayed).toBe(true);
  });
});

describe("resource routes", () => {
  const cases: [string, (p: PayMesh) => Promise<unknown>, string, string, unknown?][] = [
    ["payments.confirm", (p) => p.payments.confirm("pay_1", { payment_method: "upi" }), "POST", "/v1/payments/pay_1/confirm", { payment_method: "upi" }],
    ["payments.capture", (p) => p.payments.capture("pay_1", { amount: 100000 }), "POST", "/v1/payments/pay_1/capture", { amount: 100000 }],
    ["payments.cancel", (p) => p.payments.cancel("pay_1", { reason: "duplicate" }), "POST", "/v1/payments/pay_1/cancel", { reason: "duplicate" }],
    ["payments.review", (p) => p.payments.review("pay_1", { decision: "approve" }), "POST", "/v1/payments/pay_1/review", { decision: "approve" }],
    ["payments.timeline", (p) => p.payments.timeline("pay_1"), "GET", "/v1/payments/pay_1/timeline"],
    ["checkout.sessions.create", (p) => p.checkout.sessions.create({ amount: 1, currency: "INR", order_id: "o", return_url: "https://m/r" }), "POST", "/v1/checkout/sessions"],
    ["checkout.sessions.retrieve", (p) => p.checkout.sessions.retrieve("cs_1"), "GET", "/v1/checkout/sessions/cs_1"],
    ["checkout.sessions.expire", (p) => p.checkout.sessions.expire("cs_1"), "POST", "/v1/checkout/sessions/cs_1/expire"],
    ["refunds.create", (p) => p.refunds.create({ payment_id: "pay_1", amount: 50000 }), "POST", "/v1/refunds", { payment_id: "pay_1", amount: 50000 }],
    ["refunds.retrieve", (p) => p.refunds.retrieve("rfd_1"), "GET", "/v1/refunds/rfd_1"],
    ["refunds.sync", (p) => p.refunds.sync("rfd_1"), "POST", "/v1/refunds/rfd_1/sync"],
    ["refunds.cancel", (p) => p.refunds.cancel("rfd_1"), "POST", "/v1/refunds/rfd_1/cancel"],
    ["refunds.create taking transfers back", (p) => p.refunds.create({ payment_id: "pay_1", amount: 25000, reverse_transfers: true }), "POST", "/v1/refunds", { payment_id: "pay_1", amount: 25000, reverse_transfers: true }],
    ["refunds.transferReversal", (p) => p.refunds.transferReversal("rfd_1"), "GET", "/v1/refunds/rfd_1/transfer_reversal"],
    ["customers.create", (p) => p.customers.create({ email: "a@b.c" }), "POST", "/v1/customers"],
    ["customers.deletePaymentMethod", (p) => p.customers.deletePaymentMethod("cus_1", "pmt_1"), "DELETE", "/v1/customers/cus_1/payment_methods/pmt_1"],
    ["paymentLinks.create", (p) => p.paymentLinks.create({ amount: 1, currency: "INR" }), "POST", "/v1/payment_links"],
    ["paymentLinks.deactivate", (p) => p.paymentLinks.deactivate("plink_1"), "POST", "/v1/payment_links/plink_1/deactivate"],
    ["paymentLinks.send", (p) => p.paymentLinks.send("plink_1"), "POST", "/v1/payment_links/plink_1/send"],
    ["paymentLinks.create paid in parts with reminders", (p) => p.paymentLinks.create({ amount: 500000, currency: "INR", reference: "INV-1042", accept_partial: true, min_partial_amount: 100000, customer_notify: { email: "a@b.c" }, expires_at: "2027-01-31T00:00:00.000Z", reminder_days: [3, 7], remind_before_expiry: true }), "POST", "/v1/payment_links", { amount: 500000, currency: "INR", reference: "INV-1042", accept_partial: true, min_partial_amount: 100000, customer_notify: { email: "a@b.c" }, expires_at: "2027-01-31T00:00:00.000Z", reminder_days: [3, 7], remind_before_expiry: true }],
    ["paymentLinks.create customer chooses the amount", (p) => p.paymentLinks.create({ amount: 50000, currency: "INR", max_uses: 100, amount_type: "customer_choice", min_amount: 10000, max_amount: 500000, presets: [25000, 50000, 100000] }), "POST", "/v1/payment_links", { amount: 50000, currency: "INR", max_uses: 100, amount_type: "customer_choice", min_amount: 10000, max_amount: 500000, presets: [25000, 50000, 100000] }],
    ["paymentLinks.update amount bounds and presets", (p) => p.paymentLinks.update("plink_1", { min_amount: 20000, max_amount: 400000, presets: [30000] }), "PATCH", "/v1/payment_links/plink_1", { min_amount: 20000, max_amount: 400000, presets: [30000] }],
    ["paymentLinks.update clears amount bounds and presets", (p) => p.paymentLinks.update("plink_1", { min_amount: null, max_amount: null, presets: null }), "PATCH", "/v1/payment_links/plink_1", { min_amount: null, max_amount: null, presets: null }],
    ["paymentLinks.update sets a split plan", (p) => p.paymentLinks.update("plink_1", { transfers: [{ recipient_id: "trcp_1", amount: 2000 }] }), "PATCH", "/v1/payment_links/plink_1", { transfers: [{ recipient_id: "trcp_1", amount: 2000 }] }],
    ["paymentLinks.update ends the split plan", (p) => p.paymentLinks.update("plink_1", { transfers: null }), "PATCH", "/v1/payment_links/plink_1", { transfers: null }],
    ["paymentPages.update with an item's own split plan", (p) => p.paymentPages.update("ppg_1", { items: [{ id: "ppi_1", name: "Pot", amount: 100, transfers: [{ recipient_id: "trcp_1", percent: 90 }] }] }), "PATCH", "/v1/payment_pages/ppg_1", { items: [{ id: "ppi_1", name: "Pot", amount: 100, transfers: [{ recipient_id: "trcp_1", percent: 90 }] }] }],
    ["batches.create refunds taking transfers back", (p) => p.batches.create({ type: "refunds", rows: [{ payment_id: "pay_1", reverse_transfers: true }] }), "POST", "/v1/batches", { type: "refunds", rows: [{ payment_id: "pay_1", reverse_transfers: true }] }],
    ["paymentLinks.update", (p) => p.paymentLinks.update("plink_1", { description: "Invoice 1042", max_uses: 5, remind_before_expiry: false }), "PATCH", "/v1/payment_links/plink_1", { description: "Invoice 1042", max_uses: 5, remind_before_expiry: false }],
    ["paymentLinks.update clears fields with null", (p) => p.paymentLinks.update("plink_1", { expires_at: null, max_uses: null, customer_notify: null, reference: null, min_partial_amount: null, reminder_days: null }), "PATCH", "/v1/payment_links/plink_1", { expires_at: null, max_uses: null, customer_notify: null, reference: null, min_partial_amount: null, reminder_days: null }],
    ["paymentLinks.activate", (p) => p.paymentLinks.activate("plink_1"), "POST", "/v1/payment_links/plink_1/activate"],
    ["paymentPages.create", (p) => p.paymentPages.create({ title: "Fair", currency: "INR", slug: "fair", items: [{ name: "Ticket", amount: 50000, required: true, max_quantity: 5, stock: 0 }, { name: "Donation", amount_type: "customer_choice", amount: 10000, min_amount: 1000, max_amount: 900000 }], customer_fields: { name: "required", email: "off" }, fields: [{ key: "size", label: "Size", type: "select", options: ["S", "M"] }], theme_color: "#112233", expires_at: "2027-01-31T00:00:00.000Z" }), "POST", "/v1/payment_pages", { title: "Fair", currency: "INR", slug: "fair", items: [{ name: "Ticket", amount: 50000, required: true, max_quantity: 5, stock: 0 }, { name: "Donation", amount_type: "customer_choice", amount: 10000, min_amount: 1000, max_amount: 900000 }], customer_fields: { name: "required", email: "off" }, fields: [{ key: "size", label: "Size", type: "select", options: ["S", "M"] }], theme_color: "#112233", expires_at: "2027-01-31T00:00:00.000Z" }],
    ["paymentPages.retrieve", (p) => p.paymentPages.retrieve("ppg_1"), "GET", "/v1/payment_pages/ppg_1"],
    ["paymentPages.update keeps absent fields", (p) => p.paymentPages.update("ppg_1", { title: "Winter fair" }), "PATCH", "/v1/payment_pages/ppg_1", { title: "Winter fair" }],
    ["paymentPages.update sends null, empty lists and empty texts", (p) => p.paymentPages.update("ppg_1", { items: [{ id: "ppi_1", name: "Ticket", amount: 50000, max_quantity: 5, stock: null }, { name: "Poster", amount: 100 }], expires_at: null, fields: [], allowed_methods: [], description: "", button_text: "", success_message: "", theme_color: "", return_url: "" }), "PATCH", "/v1/payment_pages/ppg_1", { items: [{ id: "ppi_1", name: "Ticket", amount: 50000, max_quantity: 5, stock: null }, { name: "Poster", amount: 100 }], expires_at: null, fields: [], allowed_methods: [], description: "", button_text: "", success_message: "", theme_color: "", return_url: "" }],
    ["paymentPages.create with discount codes", (p) => p.paymentPages.create({ title: "Fair", currency: "INR", items: [{ name: "Ticket", amount: 50000 }], allow_coupons: true }), "POST", "/v1/payment_pages", { title: "Fair", currency: "INR", items: [{ name: "Ticket", amount: 50000 }], allow_coupons: true }],
    ["paymentPages.update turns discount codes on", (p) => p.paymentPages.update("ppg_1", { allow_coupons: true }), "PATCH", "/v1/payment_pages/ppg_1", { allow_coupons: true }],
    ["paymentPages.update turns discount codes off", (p) => p.paymentPages.update("ppg_1", { allow_coupons: false }), "PATCH", "/v1/payment_pages/ppg_1", { allow_coupons: false }],
    ["paymentPages.activate", (p) => p.paymentPages.activate("ppg_1"), "POST", "/v1/payment_pages/ppg_1/activate", {}],
    ["paymentPages.deactivate", (p) => p.paymentPages.deactivate("ppg_1"), "POST", "/v1/payment_pages/ppg_1/deactivate", {}],
    ["paymentPageOrders.retrieve", (p) => p.paymentPageOrders.retrieve("ppo_1"), "GET", "/v1/payment_page_orders/ppo_1"],
    ["paymentPageOrders.restock lines", (p) => p.paymentPageOrders.restock("ppo_1", { lines: [{ item_id: "ppi_1", quantity: 1 }] }), "POST", "/v1/payment_page_orders/ppo_1/restock", { lines: [{ item_id: "ppi_1", quantity: 1 }] }],
    ["paymentPageOrders.restock all", (p) => p.paymentPageOrders.restock("ppo_1"), "POST", "/v1/payment_page_orders/ppo_1/restock", {}],
    ["batches.create payment links", (p) => p.batches.create({ type: "payment_links", name: "December", rows: [{ amount: 100, currency: "INR", reference: "INV-1" }, { amount: 200, currency: "INR", reminder_days: [3], customer_notify: { email: "a@b.c" } }] }), "POST", "/v1/batches", { type: "payment_links", name: "December", rows: [{ amount: 100, currency: "INR", reference: "INV-1" }, { amount: 200, currency: "INR", reminder_days: [3], customer_notify: { email: "a@b.c" } }] }],
    ["batches.create refunds", (p) => p.batches.create({ type: "refunds", rows: [{ payment_id: "pay_1" }, { order_id: "order_2", amount: 500, reason: "duplicate", refund_reference: "R-2" }] }), "POST", "/v1/batches", { type: "refunds", rows: [{ payment_id: "pay_1" }, { order_id: "order_2", amount: 500, reason: "duplicate", refund_reference: "R-2" }] }],
    ["batches.retrieve", (p) => p.batches.retrieve("bat_1"), "GET", "/v1/batches/bat_1"],
    ["batches.cancel", (p) => p.batches.cancel("bat_1"), "POST", "/v1/batches/bat_1/cancel", {}],
    ["qrCodes.create", (p) => p.qrCodes.create({ usage: "single_use", amount: 25000, currency: "INR", name: "Counter 1", description: "Invoice 7", reference: "COUNTER-1", customer_id: "cus_1", connection_id: "conn_1", expires_at: "2027-01-31T00:00:00.000Z", metadata: { till: "1" } }), "POST", "/v1/qr_codes", { usage: "single_use", amount: 25000, currency: "INR", name: "Counter 1", description: "Invoice 7", reference: "COUNTER-1", customer_id: "cus_1", connection_id: "conn_1", expires_at: "2027-01-31T00:00:00.000Z", metadata: { till: "1" } }],
    ["qrCodes.create with only the currency", (p) => p.qrCodes.create({ currency: "INR" }), "POST", "/v1/qr_codes", { currency: "INR" }],
    ["qrCodes.retrieve", (p) => p.qrCodes.retrieve("qrc_1"), "GET", "/v1/qr_codes/qrc_1"],
    ["qrCodes.close", (p) => p.qrCodes.close("qrc_1"), "POST", "/v1/qr_codes/qrc_1/close", {}],
    ["qrCodes.testPayment with an amount", (p) => p.qrCodes.testPayment("qrc_1", { amount: 25000 }), "POST", "/v1/qr_codes/qrc_1/test_payment", { amount: 25000 }],
    ["qrCodes.testPayment without params", (p) => p.qrCodes.testPayment("qrc_1"), "POST", "/v1/qr_codes/qrc_1/test_payment", {}],
    ["virtualAccounts.create", (p) => p.virtualAccounts.create({ receivers: ["bank_account", "vpa"], currency: "INR", name: "Acme Traders", description: "Invoices", reference: "ACME-2026", customer_id: "cus_1", connection_id: "conn_1", expires_at: "2027-01-31T00:00:00.000Z", metadata: { region: "west" } }), "POST", "/v1/virtual_accounts", { receivers: ["bank_account", "vpa"], currency: "INR", name: "Acme Traders", description: "Invoices", reference: "ACME-2026", customer_id: "cus_1", connection_id: "conn_1", expires_at: "2027-01-31T00:00:00.000Z", metadata: { region: "west" } }],
    ["virtualAccounts.create without params", (p) => p.virtualAccounts.create(), "POST", "/v1/virtual_accounts", {}],
    ["virtualAccounts.retrieve", (p) => p.virtualAccounts.retrieve("vacc_1"), "GET", "/v1/virtual_accounts/vacc_1"],
    ["virtualAccounts.close", (p) => p.virtualAccounts.close("vacc_1"), "POST", "/v1/virtual_accounts/vacc_1/close", {}],
    ["virtualAccounts.testTransfer", (p) => p.virtualAccounts.testTransfer("vacc_1", { amount: 2500000, mode: "RTGS" }), "POST", "/v1/virtual_accounts/vacc_1/test_transfer", { amount: 2500000, mode: "RTGS" }],
    ["virtualAccounts.testTransfer with only the amount", (p) => p.virtualAccounts.testTransfer("vacc_1", { amount: 100 }), "POST", "/v1/virtual_accounts/vacc_1/test_transfer", { amount: 100 }],
    ["transferRecipients.create", (p) => p.transferRecipients.create({ provider_account_id: "acc_GRWKk7qQsLnDjX", name: "Seller A", connection_id: "conn_1", reference: "seller-a", metadata: { tier: "gold" } }), "POST", "/v1/transfer_recipients", { provider_account_id: "acc_GRWKk7qQsLnDjX", name: "Seller A", connection_id: "conn_1", reference: "seller-a", metadata: { tier: "gold" } }],
    ["transferRecipients.retrieve", (p) => p.transferRecipients.retrieve("trcp_1"), "GET", "/v1/transfer_recipients/trcp_1"],
    ["transferRecipients.update", (p) => p.transferRecipients.update("trcp_1", { name: "Seller A Ltd", status: "disabled", metadata: {} }), "PATCH", "/v1/transfer_recipients/trcp_1", { name: "Seller A Ltd", status: "disabled", metadata: {} }],
    ["transfers.create", (p) => p.transfers.create("pay_1", { transfers: [{ recipient_id: "trcp_1", amount: 60000, description: "Order 1042", metadata: { order: "1042" } }, { recipient_id: "trcp_2", amount: 30000, on_hold: true, hold_until: "2027-01-31T00:00:00.000Z" }] }), "POST", "/v1/payments/pay_1/transfers", { transfers: [{ recipient_id: "trcp_1", amount: 60000, description: "Order 1042", metadata: { order: "1042" } }, { recipient_id: "trcp_2", amount: 30000, on_hold: true, hold_until: "2027-01-31T00:00:00.000Z" }] }],
    ["transfers.retrieve", (p) => p.transfers.retrieve("xfr_1"), "GET", "/v1/transfers/xfr_1"],
    ["transfers.reverse with an amount", (p) => p.transfers.reverse("xfr_1", { amount: 20000 }), "POST", "/v1/transfers/xfr_1/reversals", { amount: 20000 }],
    ["transfers.reverse without params", (p) => p.transfers.reverse("xfr_1"), "POST", "/v1/transfers/xfr_1/reversals", {}],
    ["transfers.hold until a time", (p) => p.transfers.hold("xfr_1", { hold_until: "2027-01-31T00:00:00.000Z" }), "POST", "/v1/transfers/xfr_1/hold", { hold_until: "2027-01-31T00:00:00.000Z" }],
    ["transfers.hold without params", (p) => p.transfers.hold("xfr_1"), "POST", "/v1/transfers/xfr_1/hold", {}],
    ["transfers.release", (p) => p.transfers.release("xfr_1"), "POST", "/v1/transfers/xfr_1/release", {}],
    ["transfers.retrievePlan", (p) => p.transfers.retrievePlan("pay_1"), "GET", "/v1/payments/pay_1/transfer_plan"],
    ["payments.create with a split plan", (p) => p.payments.create({ amount: 100000, currency: "INR", order_id: "o", transfers: [{ recipient_id: "trcp_1", percent: 87.5, description: "Seller share" }, { recipient_id: "trcp_2", amount: 2000, on_hold: true, hold_days: 7 }] }), "POST", "/v1/payments", { amount: 100000, currency: "INR", order_id: "o", transfers: [{ recipient_id: "trcp_1", percent: 87.5, description: "Seller share" }, { recipient_id: "trcp_2", amount: 2000, on_hold: true, hold_days: 7 }] }],
    ["checkout.sessions.create with a split plan", (p) => p.checkout.sessions.create({ amount: 100000, currency: "INR", order_id: "o", return_url: "https://m/r", transfers: [{ recipient_id: "trcp_1", amount: 60000 }, { recipient_id: "trcp_2", percent: 12.25, on_hold: true, hold_days: 0 }] }), "POST", "/v1/checkout/sessions", { amount: 100000, currency: "INR", order_id: "o", return_url: "https://m/r", transfers: [{ recipient_id: "trcp_1", amount: 60000 }, { recipient_id: "trcp_2", percent: 12.25, on_hold: true, hold_days: 0 }] }],
    ["paymentLinks.create with a split plan", (p) => p.paymentLinks.create({ amount: 50000, currency: "INR", description: "Handmade lamp", transfers: [{ recipient_id: "trcp_1", percent: 87.5 }, { recipient_id: "trcp_2", amount: 2000, on_hold: true, hold_days: 7 }] }), "POST", "/v1/payment_links", { amount: 50000, currency: "INR", description: "Handmade lamp", transfers: [{ recipient_id: "trcp_1", percent: 87.5 }, { recipient_id: "trcp_2", amount: 2000, on_hold: true, hold_days: 7 }] }],
    ["mandates.createExecution", (p) => p.mandates.createExecution("mdt_1", { amount: 49900, order_id: "o" }), "POST", "/v1/mandates/mdt_1/executions"],
    ["mandates.pause", (p) => p.mandates.pause("mdt_1"), "POST", "/v1/mandates/mdt_1/pause"],
    ["mandates.resume", (p) => p.mandates.resume("mdt_1"), "POST", "/v1/mandates/mdt_1/resume"],
    ["mandates.revoke", (p) => p.mandates.revoke("mdt_1"), "POST", "/v1/mandates/mdt_1/revoke"],
    ["plans.create daily", (p) => p.plans.create({ name: "Milk", amount: 4900, currency: "INR", frequency: "daily" }), "POST", "/v1/plans", { name: "Milk", amount: 4900, currency: "INR", frequency: "daily" }],
    ["plans.update", (p) => p.plans.update("plan_1", { active: false }), "PATCH", "/v1/plans/plan_1"],
    ["coupons.create", (p) => p.coupons.create({ code: "welcome10", name: "Welcome", percent_off: 1000, duration: "once" }), "POST", "/v1/coupons", { code: "welcome10", name: "Welcome", percent_off: 1000, duration: "once" }],
    ["coupons.retrieve", (p) => p.coupons.retrieve("cpn_1"), "GET", "/v1/coupons/cpn_1"],
    ["coupons.update", (p) => p.coupons.update("cpn_1", { active: false }), "PATCH", "/v1/coupons/cpn_1", { active: false }],
    ["coupons.create for payment pages", (p) => p.coupons.create({ code: "FAIR10", name: "Fair", amount_off: 5000, currency: "INR", duration: "once", applies_to: ["subscriptions", "payment_pages"] }), "POST", "/v1/coupons", { code: "FAIR10", name: "Fair", amount_off: 5000, currency: "INR", duration: "once", applies_to: ["subscriptions", "payment_pages"] }],
    ["coupons.update applies_to", (p) => p.coupons.update("cpn_1", { applies_to: ["payment_pages"] }), "PATCH", "/v1/coupons/cpn_1", { applies_to: ["payment_pages"] }],
    ["subscriptions.create with a coupon", (p) => p.subscriptions.create({ customer_id: "cus_1", plan_id: "plan_1", mandate_id: "mdt_1", coupon: "WELCOME10" }), "POST", "/v1/subscriptions", { customer_id: "cus_1", plan_id: "plan_1", mandate_id: "mdt_1", coupon: "WELCOME10" }],
    ["subscriptions.update gives a coupon", (p) => p.subscriptions.update("sub_1", { coupon: "cpn_1" }), "PATCH", "/v1/subscriptions/sub_1", { coupon: "cpn_1" }],
    ["subscriptions.update removes the coupon", (p) => p.subscriptions.update("sub_1", { coupon: null }), "PATCH", "/v1/subscriptions/sub_1", { coupon: null }],
    ["subscriptions.create", (p) => p.subscriptions.create({ customer_id: "cus_1", plan_id: "plan_1", method: { type: "upi" } }), "POST", "/v1/subscriptions"],
    ["subscriptions.cancel", (p) => p.subscriptions.cancel("sub_1", { at_period_end: true }), "POST", "/v1/subscriptions/sub_1/cancel"],
    ["subscriptions.changeMandate to an existing mandate", (p) => p.subscriptions.changeMandate("sub_1", { mandate_id: "mdt_2" }), "POST", "/v1/subscriptions/sub_1/mandate_change", { mandate_id: "mdt_2" }],
    ["subscriptions.changeMandate to a new mandate", (p) => p.subscriptions.changeMandate("sub_1", { method: { type: "upi" }, max_amount: 50000, return_url: "https://m.example/done" }), "POST", "/v1/subscriptions/sub_1/mandate_change", { method: { type: "upi" }, max_amount: 50000, return_url: "https://m.example/done" }],
    ["subscriptions.cancelMandateChange", (p) => p.subscriptions.cancelMandateChange("sub_1"), "POST", "/v1/subscriptions/sub_1/mandate_change/cancel", {}],
    ["subscriptions.refundCredit", (p) => p.subscriptions.refundCredit("sub_1", { amount: 1000 }), "POST", "/v1/subscriptions/sub_1/refund_credit", { amount: 1000 }],
    ["subscriptions.refundCredit of all of it", (p) => p.subscriptions.refundCredit("sub_1"), "POST", "/v1/subscriptions/sub_1/refund_credit", {}],
    ["subscriptions.retryCharge", (p) => p.subscriptions.retryCharge("sub_1", "sch_1"), "POST", "/v1/subscriptions/sub_1/charges/sch_1/retry"],
    ["subscriptions.update with proration", (p) => p.subscriptions.update("sub_1", { plan_id: "plan_2", proration: "next_payment" }), "PATCH", "/v1/subscriptions/sub_1", { plan_id: "plan_2", proration: "next_payment" }],
    ["invoices.create", (p) => p.invoices.create("pay_1", { place_of_supply: "KA" }), "POST", "/v1/payments/pay_1/invoice", { place_of_supply: "KA" }],
    ["invoices.create without params", (p) => p.invoices.create("pay_1"), "POST", "/v1/payments/pay_1/invoice", {}],
    ["invoices.retrieve", (p) => p.invoices.retrieve("inv_1"), "GET", "/v1/invoices/inv_1"],
    ["invoices.createCreditNote", (p) => p.invoices.createCreditNote("inv_1", { amount: 500, reason: "Discount" }), "POST", "/v1/invoices/inv_1/credit_notes", { amount: 500, reason: "Discount" }],
    ["disputes.submitEvidence", (p) => p.disputes.submitEvidence("dp_1", { file_ids: ["file_1"] }), "POST", "/v1/disputes/dp_1/evidence"],
    ["disputes.submitEvidence with a defence reason", (p) => p.disputes.submitEvidence("dp_1", { file_ids: ["file_1"], defense_reason: "SupplyDefenseMaterial", document_types: { file_1: "DefenseMaterial" } }), "POST", "/v1/disputes/dp_1/evidence", { file_ids: ["file_1"], defense_reason: "SupplyDefenseMaterial", document_types: { file_1: "DefenseMaterial" } }],
    ["disputes.submitEvidence removes the defence reason", (p) => p.disputes.submitEvidence("dp_1", { defense_reason: "" }), "POST", "/v1/disputes/dp_1/evidence", { defense_reason: "" }],
    ["disputes.accept", (p) => p.disputes.accept("dp_1"), "POST", "/v1/disputes/dp_1/accept"],
    ["disputes.recordAccepted", (p) => p.disputes.recordAccepted("dp_1"), "POST", "/v1/disputes/dp_1/accept", { handled_externally: true }],
    ["events.retrieve", (p) => p.events.retrieve("evt_1"), "GET", "/v1/events/evt_1"],
    ["admin.connections.rotateCredentials", (p) => p.admin.connections.rotateCredentials("conn_1", { credentials: { key_id: "k" }, overlap_hours: 24 }), "POST", "/v1/admin/connections/conn_1/rotate_credentials"],
    ["admin.connections.overrideHealth", (p) => p.admin.connections.overrideHealth("conn_1", { method: "upi", state: "forced_open" }), "POST", "/v1/admin/connections/conn_1/health/override"],
    ["admin.connections.enable", (p) => p.admin.connections.enable("conn_1"), "POST", "/v1/admin/connections/conn_1/enable"],
    ["admin.connections.enableSkippingCheck", (p) => p.admin.connections.enableSkippingCheck("conn_1", "Took payments for years"), "POST", "/v1/admin/connections/conn_1/enable", { skip_check: true, skip_check_reason: "Took payments for years" }],
    ["admin.connections.health", (p) => p.admin.connections.health("conn_1"), "GET", "/v1/admin/connections/conn_1/health"],
    ["admin.routingPolicies.update", (p) => p.admin.routingPolicies.update("rtp_1", { draft: {} }), "PUT", "/v1/admin/routing_policies/rtp_1"],
    ["admin.routingPolicies.rollback", (p) => p.admin.routingPolicies.rollback("rtp_1", { version: 3 }), "POST", "/v1/admin/routing_policies/rtp_1/rollback", { version: 3 }],
    ["admin.routingPolicies.simulate", (p) => p.admin.routingPolicies.simulate({ payment: { amount: 1, currency: "INR", payment_method: "upi" } }), "POST", "/v1/admin/routing/simulate"],
    ["admin.routingDecisions.replay", (p) => p.admin.routingDecisions.replay("rd_1"), "POST", "/v1/admin/routing/decisions/rd_1/replay"],
    ["admin.webhookEndpoints.rotateSecret", (p) => p.admin.webhookEndpoints.rotateSecret("we_1", { overlap_hours: 24 }), "POST", "/v1/admin/webhook_endpoints/we_1/rotate_secret"],
    ["admin.webhookEndpoints.delete", (p) => p.admin.webhookEndpoints.delete("we_1"), "DELETE", "/v1/admin/webhook_endpoints/we_1"],
    ["admin.connections.verification", (p) => p.admin.connections.verification("conn_1"), "GET", "/v1/admin/connections/conn_1/verification"],
    ["admin.goLive.get", (p) => p.admin.goLive.get(), "GET", "/v1/admin/go_live"],
    ["customerPortal.sessions.list", async (p) => { await p.customerPortal.sessions.list({ customer: "cus_1", status: "open" }); }, "GET", "/v1/customer_portal/sessions"],
    ["customerPortal.sessions.create details", (p) => p.customerPortal.sessions.create({ customer: "cus_1", allow_details_update: true }), "POST", "/v1/customer_portal/sessions", { customer: "cus_1", allow_details_update: true }],
    ["admin.connections.testPayment", (p) => p.admin.connections.testPayment("conn_1", { amount: 100, currency: "INR" }), "POST", "/v1/admin/connections/conn_1/test_payment", { amount: 100, currency: "INR" }],
    ["admin.alerts.list", async (p) => { await p.admin.alerts.list({ status: "open" }); }, "GET", "/v1/admin/alerts"],
    ["admin.alertChannels.create", (p) => p.admin.alertChannels.create({ type: "email", name: "Ops", email: "ops@example.com" }), "POST", "/v1/admin/alert_channels"],
    ["admin.alertChannels.update", (p) => p.admin.alertChannels.update("alc_1", { status: "paused" }), "PATCH", "/v1/admin/alert_channels/alc_1"],
    ["admin.alertChannels.delete", (p) => p.admin.alertChannels.delete("alc_1"), "DELETE", "/v1/admin/alert_channels/alc_1"],
    ["admin.alertChannels.test", (p) => p.admin.alertChannels.test("alc_1"), "POST", "/v1/admin/alert_channels/alc_1/test"],
    ["admin.messageEndpoints.create", (p) => p.admin.messageEndpoints.create({ url: "https://hooks.example.com/sms", channel: "sms", kinds: ["payment_link", "receipt"] }), "POST", "/v1/admin/message_endpoints", { url: "https://hooks.example.com/sms", channel: "sms", kinds: ["payment_link", "receipt"] }],
    ["admin.messageEndpoints.list", async (p) => { await p.admin.messageEndpoints.list(); }, "GET", "/v1/admin/message_endpoints"],
    ["admin.messageEndpoints.update", (p) => p.admin.messageEndpoints.update("mep_1", { status: "paused" }), "PATCH", "/v1/admin/message_endpoints/mep_1", { status: "paused" }],
    ["admin.messageEndpoints.update kinds", (p) => p.admin.messageEndpoints.update("mep_1", { kinds: ["subscription_started"] }), "PATCH", "/v1/admin/message_endpoints/mep_1", { kinds: ["subscription_started"] }],
    ["admin.messageEndpoints.delete", (p) => p.admin.messageEndpoints.delete("mep_1"), "DELETE", "/v1/admin/message_endpoints/mep_1"],
    ["admin.messageEndpoints.test", (p) => p.admin.messageEndpoints.test("mep_1", { to: "+919800000000" }), "POST", "/v1/admin/message_endpoints/mep_1/test", { to: "+919800000000" }],
    ["admin.reportSchedules.create summary", (p) => p.admin.reportSchedules.create({ kind: "summary", name: "Weekly sales", frequency: "weekly", weekday: 1, hour: 8, currency: "INR", recipients: ["usr_1", "usr_2"] }), "POST", "/v1/admin/report_schedules", { kind: "summary", name: "Weekly sales", frequency: "weekly", weekday: 1, hour: 8, currency: "INR", recipients: ["usr_1", "usr_2"] }],
    ["admin.reportSchedules.create export", (p) => p.admin.reportSchedules.create({ kind: "export", name: "Month end", frequency: "monthly", month_day: 1, objects: ["payments", "refunds"], format: "jsonl", recipients: ["usr_1"] }), "POST", "/v1/admin/report_schedules", { kind: "export", name: "Month end", frequency: "monthly", month_day: 1, objects: ["payments", "refunds"], format: "jsonl", recipients: ["usr_1"] }],
    ["admin.reportSchedules.list", async (p) => { await p.admin.reportSchedules.list(); }, "GET", "/v1/admin/report_schedules"],
    ["admin.reportSchedules.retrieve", (p) => p.admin.reportSchedules.retrieve("rps_1"), "GET", "/v1/admin/report_schedules/rps_1"],
    ["admin.reportSchedules.update pauses", (p) => p.admin.reportSchedules.update("rps_1", { status: "paused" }), "PATCH", "/v1/admin/report_schedules/rps_1", { status: "paused" }],
    ["admin.reportSchedules.update every field", (p) => p.admin.reportSchedules.update("rps_1", { name: "Daily", frequency: "daily", weekday: 3, month_day: 15, hour: 0, currency: "USD", objects: ["invoices"], format: "csv", recipients: ["usr_3"], status: "active" }), "PATCH", "/v1/admin/report_schedules/rps_1", { name: "Daily", frequency: "daily", weekday: 3, month_day: 15, hour: 0, currency: "USD", objects: ["invoices"], format: "csv", recipients: ["usr_3"], status: "active" }],
    ["admin.reportSchedules.update currency back to the account's", (p) => p.admin.reportSchedules.update("rps_1", { currency: "" }), "PATCH", "/v1/admin/report_schedules/rps_1", { currency: "" }],
    ["admin.reportSchedules.listRecipients", async (p) => { await p.admin.reportSchedules.listRecipients({ kind: "export" }); }, "GET", "/v1/admin/report_recipients"],
    ["admin.reportSchedules.delete", (p) => p.admin.reportSchedules.delete("rps_1"), "DELETE", "/v1/admin/report_schedules/rps_1"],
    ["admin.reportSchedules.send", (p) => p.admin.reportSchedules.send("rps_1"), "POST", "/v1/admin/report_schedules/rps_1/send", {}],
    ["admin.reportSchedules.listRuns", async (p) => { await p.admin.reportSchedules.listRuns("rps_1"); }, "GET", "/v1/admin/report_schedules/rps_1/runs"],
    ["admin.events.redeliver", (p) => p.admin.events.redeliver("evt_1", { endpoint_id: "we_1" }), "POST", "/v1/admin/events/evt_1/redeliver", { endpoint_id: "we_1" }],
    ["admin.apiKeys.roll", (p) => p.admin.apiKeys.roll("key_1"), "POST", "/v1/admin/api_keys/key_1/roll"],
    ["admin.apiKeys.update", (p) => p.admin.apiKeys.update("key_1", { daily_refund_limit: null, ip_allowlist: [] }), "PATCH", "/v1/admin/api_keys/key_1", { daily_refund_limit: null, ip_allowlist: [] }],
    ["admin.apiKeys.delete", (p) => p.admin.apiKeys.delete("key_1"), "DELETE", "/v1/admin/api_keys/key_1"],
    ["admin.reconciliation.createRun", (p) => p.admin.reconciliation.createRun({ connection_id: "conn_1", source: "provider_api", period_start: "a", period_end: "b" }), "POST", "/v1/admin/reconciliation/runs"],
    ["admin.reconciliation.resolveItem", (p) => p.admin.reconciliation.resolveItem("ri_1", { resolution: "accepted", note: "n" }), "POST", "/v1/admin/reconciliation/items/ri_1/resolve"],
    ["admin.reconciliation.retrieveSettlement", (p) => p.admin.reconciliation.retrieveSettlement("stl_1"), "GET", "/v1/admin/settlements/stl_1"],
    ["admin.reconciliation.checkSettlementBank", (p) => p.admin.reconciliation.checkSettlementBank("stl_1", { status: "received" }), "POST", "/v1/admin/settlements/stl_1/bank_check"],
    ["admin.reconciliation.settlementSummary", (p) => p.admin.reconciliation.settlementSummary(), "GET", "/v1/admin/settlements/summary"],
    ["admin.reconciliation.feeAudit", (p) => p.admin.reconciliation.feeAudit({ connection_id: "conn_1" }), "GET", "/v1/admin/reconciliation/fee_audit"],
    ["admin.analytics.overview", (p) => p.admin.analytics.overview(), "GET", "/v1/admin/analytics/overview"],
    ["admin.analytics.summary", (p) => p.admin.analytics.summary({ group_by: "connection,method" }), "GET", "/v1/admin/analytics/summary"],
    ["admin.analytics.timeseries", (p) => p.admin.analytics.timeseries({ metric: "success_rate", interval: "hour" }), "GET", "/v1/admin/analytics/timeseries"],
    ["admin.analytics.subscriptionMetrics", (p) => p.admin.analytics.subscriptionMetrics(), "GET", "/v1/admin/analytics/subscriptions"],
    ["admin.analytics.listMrrMovements", async (p) => { await p.admin.analytics.listMrrMovements(); }, "GET", "/v1/admin/analytics/subscriptions/movements"],
    ["admin.analytics.revenue", (p) => p.admin.analytics.revenue(), "GET", "/v1/admin/analytics/revenue"],
    ["admin.analytics.breakdown", (p) => p.admin.analytics.breakdown(), "GET", "/v1/admin/analytics/breakdown"],
    ["admin.analytics.customers", (p) => p.admin.analytics.customers(), "GET", "/v1/admin/analytics/customers"],
    ["admin.analytics.funnel", (p) => p.admin.analytics.funnel(), "GET", "/v1/admin/analytics/funnel"],
  ];

  it.each(cases)("%s", async (_name, call, method, path, body) => {
    const { paymesh, calls } = client([{ status: 200, body: { id: "x" } }]);
    await call(paymesh);
    expect(calls[0]!.method).toBe(method);
    expect(calls[0]!.url.pathname).toBe(path);
    if (body !== undefined) expect(JSON.parse(calls[0]!.body!)).toEqual(body);
  });

  it("customerPortal.sessions.create sends the body and returns the one-time url; expire revokes", async () => {
    const created = { id: "cps_1", object: "customer_portal_session", customer_id: "cus_1", url: "https://pay.example/portal/cps_1?token=tok", return_url: "https://shop.example/account", expires_at: "2026-12-10T01:00:00.000Z", revoked_at: null, livemode: false, created_at: "2026-12-10T00:00:00.000Z" };
    const { url: _url, ...expired } = { ...created, revoked_at: "2026-12-10T00:05:00.000Z" };
    const { paymesh, calls } = client([{ status: 201, body: created }, { status: 200, body: expired }]);
    const s = await paymesh.customerPortal.sessions.create({ customer: "cus_1", return_url: "https://shop.example/account", expires_in: 86400 });
    expect(calls[0]!.method).toBe("POST");
    expect(calls[0]!.url.pathname).toBe("/v1/customer_portal/sessions");
    expect(JSON.parse(calls[0]!.body!)).toEqual({ customer: "cus_1", return_url: "https://shop.example/account", expires_in: 86400 });
    expect(calls[0]!.headers["idempotency-key"]).toBeTruthy();
    expect(s.url).toBe("https://pay.example/portal/cps_1?token=tok");
    expect(s.revoked_at).toBeNull();
    const e = await paymesh.customerPortal.sessions.expire("cps_1");
    expect(calls[1]!.method).toBe("POST");
    expect(calls[1]!.url.pathname).toBe("/v1/customer_portal/sessions/cps_1/expire");
    expect(JSON.parse(calls[1]!.body!)).toEqual({});
    expect(e.url).toBeUndefined();
    expect(e.revoked_at).toBe("2026-12-10T00:05:00.000Z");
  });

  it("admin.messageEndpoints.create returns the secret once; customerMessages.list auto-pages with filters", async () => {
    const ep = { id: "mep_1", object: "message_endpoint", channel: "whatsapp", target: "hooks.example.com", kinds: ["payment_link"], status: "active", last_sent_at: null, last_error: null, last_error_at: null, livemode: false, created_at: "2026-12-01T00:00:00Z" };
    const msg = (id: string) => ({ id, object: "customer_message", endpoint_id: "mep_1", channel: "whatsapp", kind: "payment_link", object_type: "payment_link", object_id: "plink_1", to: "+91******0000", status: "failed", attempts: 3, last_error: "HTTP 500", livemode: false, created_at: "2026-12-01T00:00:00Z", sent_at: null });
    const { paymesh, calls } = client([
      { status: 201, body: { ...ep, secret: "whsec_abc" } },
      { status: 200, body: { object: "list", data: [ep], has_more: false, next_cursor: null } },
      { status: 200, body: { object: "message_endpoint_test", message_id: "msg_9", delivered: false, error: "HTTP 500" } },
      { status: 200, body: { object: "list", data: [msg("msg_2")], has_more: true, next_cursor: "msg_2" } },
      { status: 200, body: { object: "list", data: [msg("msg_1")], has_more: false, next_cursor: "msg_1" } },
    ]);
    const created = await paymesh.admin.messageEndpoints.create({ url: "https://hooks.example.com/wa", channel: "whatsapp", kinds: ["payment_link"] });
    expect(created.secret).toBe("whsec_abc");
    expect(calls[0]!.headers["idempotency-key"]).toBeTruthy();
    const listed = await paymesh.admin.messageEndpoints.list();
    expect(listed.data[0]!.secret).toBeUndefined();
    const t = await paymesh.admin.messageEndpoints.test("mep_1", { to: "+919800000000" });
    expect(t.delivered).toBe(false);
    expect(t.error).toBe("HTTP 500");
    const all = await paymesh.admin.customerMessages.list({ status: "failed", object_id: "plink_1" }).toArray();
    expect(all.map((m) => m.id)).toEqual(["msg_2", "msg_1"]);
    expect(all[1]!.to).toBe("+91******0000");
    expect(calls[3]!.url.pathname).toBe("/v1/admin/customer_messages");
    expect(calls[3]!.url.searchParams.get("status")).toBe("failed");
    expect(calls[4]!.url.searchParams.get("starting_after")).toBe("msg_2");
    expect(calls[4]!.url.searchParams.get("object_id")).toBe("plink_1");
  });

  it("admin.reportSchedules: headers on every call, paused update, delete, send now and paged runs", async () => {
    const sched = { id: "rps_1", object: "report_schedule", kind: "summary", name: "Weekly sales", frequency: "weekly", weekday: 1, hour: 9, currency: "INR", recipients: ["usr_1"], status: "active", next_run_at: "2026-12-21T03:30:00Z", livemode: false, created_at: "2026-12-14T00:00:00Z", updated_at: "2026-12-14T00:00:00Z" };
    const run = (id: string, manual: boolean) => ({ id, object: "report_run", schedule_id: "rps_1", period_from: "2026-12-07T00:00:00Z", period_to: "2026-12-14T00:00:00Z", manual, status: "sent", recipients: 1, created_at: "2026-12-14T03:30:00Z", sent_at: "2026-12-14T03:30:05Z" });
    const { paymesh, calls } = client([
      { status: 201, body: sched },
      { status: 200, body: { object: "list", data: [sched], has_more: false, next_cursor: null } },
      { status: 200, body: sched },
      { status: 200, body: { ...sched, status: "paused", next_run_at: null } },
      { status: 201, body: { ...run("rpr_3", true), status: "pending", sent_at: null } },
      { status: 200, body: { object: "list", data: [run("rpr_2", false)], has_more: true, next_cursor: "rpr_2" } },
      { status: 200, body: { object: "list", data: [{ ...run("rpr_1", false), status: "failed", recipients: 0, error: "no recipient may see it" }], has_more: false, next_cursor: null } },
      { status: 200, body: { id: "rps_1", object: "report_schedule", deleted: true } },
    ]);

    const created = await paymesh.admin.reportSchedules.create({ kind: "summary", name: "Weekly sales", frequency: "weekly", weekday: 1, recipients: ["usr_1"] }, { idempotencyKey: "idem-rps" });
    expect(created.id).toBe("rps_1");
    expect(calls[0]!.headers["idempotency-key"]).toBe("idem-rps");
    expect(calls[0]!.headers["content-type"]).toBe("application/json");
    expect(calls[0]!.headers["authorization"]).toBe("Bearer sk_test_123");

    const page = await paymesh.admin.reportSchedules.list({ limit: 20 });
    expect(page.data[0]!.next_run_at).toBe("2026-12-21T03:30:00Z");
    expect(calls[1]!.url.searchParams.get("limit")).toBe("20");
    expect(calls[1]!.headers["idempotency-key"]).toBeUndefined();
    expect(calls[1]!.body).toBeUndefined();

    await paymesh.admin.reportSchedules.retrieve("rps_1");
    expect(calls[2]!.headers["idempotency-key"]).toBeUndefined();

    const paused = await paymesh.admin.reportSchedules.update("rps_1", { status: "paused" });
    expect(paused.status).toBe("paused");
    expect(paused.next_run_at).toBeNull();
    expect(JSON.parse(calls[3]!.body!)).toEqual({ status: "paused" });
    expect(calls[3]!.headers["idempotency-key"]).toBeTruthy();

    const sent = await paymesh.admin.reportSchedules.send("rps_1", { idempotencyKey: "idem-send" });
    expect(sent.object).toBe("report_run");
    expect(sent.manual).toBe(true);
    expect(sent.sent_at).toBeNull();
    expect(sent.lastResponse.status).toBe(201);
    expect(calls[4]!.method).toBe("POST");
    expect(calls[4]!.url.pathname).toBe("/v1/admin/report_schedules/rps_1/send");
    expect(calls[4]!.headers["idempotency-key"]).toBe("idem-send");

    const runs = await paymesh.admin.reportSchedules.listRuns("rps_1", { limit: 1 }).toArray();
    expect(runs.map((r) => r.id)).toEqual(["rpr_2", "rpr_1"]);
    expect(runs[1]!.error).toBe("no recipient may see it");
    expect(calls[5]!.url.pathname).toBe("/v1/admin/report_schedules/rps_1/runs");
    expect(calls[5]!.url.searchParams.get("starting_after")).toBeNull();
    expect(calls[6]!.url.pathname).toBe("/v1/admin/report_schedules/rps_1/runs");
    expect(calls[6]!.url.searchParams.get("starting_after")).toBe("rpr_2");
    expect(calls[6]!.url.searchParams.get("limit")).toBe("1");

    const deleted = await paymesh.admin.reportSchedules.delete("rps_1");
    expect(deleted).toMatchObject({ id: "rps_1", object: "report_schedule", deleted: true });
    expect(calls[7]!.method).toBe("DELETE");
    expect(calls[7]!.body).toBeUndefined();
    expect(calls[7]!.headers["idempotency-key"]).toBeTruthy();
  });

  it("admin.reportSchedules.listRecipients sends kind and parses the members", async () => {
    const { paymesh, calls } = client([
      { status: 200, body: { object: "list", data: [{ id: "usr_1", object: "report_recipient", name: "Asha", email: "asha@example.com", role: "owner" }, { id: "usr_2", object: "report_recipient", email: "ravi@example.com", role: "finance" }], has_more: false, next_cursor: null } },
    ]);
    const page = await paymesh.admin.reportSchedules.listRecipients({ kind: "summary" });
    expect(page.data.map((r) => r.id)).toEqual(["usr_1", "usr_2"]);
    expect(page.data[0]!.name).toBe("Asha");
    expect(page.data[1]!.name).toBeUndefined();
    expect(page.data[1]!.role).toBe("finance");
    expect(calls[0]!.method).toBe("GET");
    expect(calls[0]!.url.pathname).toBe("/v1/admin/report_recipients");
    expect(calls[0]!.url.search).toBe("?kind=summary");
    expect(calls[0]!.headers["idempotency-key"]).toBeUndefined();
    expect(calls[0]!.body).toBeUndefined();
  });

  it("paymentPages.list filters and auto-pages, and retrieve expands the QR code", async () => {
    const page = (id: string) => ({ id, object: "payment_page", url: "https://pay.example/page/fair", slug: "fair", status: "active", title: "Fair", currency: "INR", items: [{ id: "ppi_1", name: "Ticket", amount_type: "fixed", amount: 50000, required: true, max_quantity: 5, stock: null, sold: 7 }], customer_fields: { name: "required", email: "required", phone: "optional" }, fields: [], expires_at: null, orders_paid: 7, amount_paid: 350000, livemode: false, created_at: "2026-12-10T00:00:00.000Z", updated_at: "2026-12-10T00:00:00.000Z" });
    const { paymesh, calls } = client([
      { status: 200, body: { object: "list", data: [page("ppg_2")], has_more: true, next_cursor: "ppg_2" } },
      { status: 200, body: { object: "list", data: [page("ppg_1")], has_more: false, next_cursor: "ppg_1" } },
      { status: 200, body: { ...page("ppg_1"), qr_code: "<svg/>" } },
    ]);
    const all = await paymesh.paymentPages.list({ status: "active", limit: 1 }).toArray();
    expect(all.map((p) => p.id)).toEqual(["ppg_2", "ppg_1"]);
    expect(all[0]!.items[0]!.stock).toBeNull();
    expect(all[0]!.items[0]!.sold).toBe(7);
    expect(calls[0]!.url.pathname).toBe("/v1/payment_pages");
    expect(calls[1]!.url.search).toBe("?status=active&limit=1&starting_after=ppg_2");
    const p = await paymesh.paymentPages.retrieve("ppg_1", { expand: ["qr_code"] });
    expect(p.qr_code).toBe("<svg/>");
    expect(calls[2]!.url.searchParams.getAll("expand[]")).toEqual(["qr_code"]);
    expect(calls[2]!.headers["idempotency-key"]).toBeUndefined();
  });

  it("paymentPages and batches send an Idempotency-Key on every write", async () => {
    const { paymesh, calls } = client([{ status: 200, body: { id: "x" } }]);
    await paymesh.paymentPages.create({ title: "Fair", currency: "INR", items: [{ name: "Ticket", amount: 1 }] });
    await paymesh.paymentPages.update("ppg_1", { title: "Fair" }, { idempotencyKey: "page-1" });
    await paymesh.paymentPages.activate("ppg_1");
    await paymesh.paymentPages.deactivate("ppg_1");
    await paymesh.batches.create({ type: "refunds", rows: [{ payment_id: "pay_1" }] }, { idempotencyKey: "batch-1" });
    await paymesh.batches.cancel("bat_1");
    const keys = calls.map((c) => c.headers["idempotency-key"]);
    expect(keys[1]).toBe("page-1");
    expect(keys[4]).toBe("batch-1");
    for (const i of [0, 2, 3, 5]) expect(keys[i]).toMatch(UUID_V4);
  });

  it("paymentPageOrders.list sends every filter and auto-pages", async () => {
    const order = (id: string) => ({ id, object: "payment_page_order", payment_page_id: "ppg_1", checkout_session_id: "cs_1", payment_id: "pay_1", status: "paid", amount: 100000, currency: "INR", lines: [{ item_id: "ppi_1", name: "Ticket", unit_amount: 50000, quantity: 2, amount: 100000 }], customer: { name: "Asha", email: "asha@example.com" }, answers: [{ key: "size", label: "Size", value: "M" }], paid_at: "2026-12-10T00:05:00.000Z", livemode: false, created_at: "2026-12-10T00:00:00.000Z" });
    const { paymesh, calls } = client([
      { status: 200, body: { object: "list", data: [order("ppo_2")], has_more: true, next_cursor: "ppo_2" } },
      { status: 200, body: { object: "list", data: [order("ppo_1")], has_more: false, next_cursor: "ppo_1" } },
      { status: 200, body: order("ppo_1") },
    ]);
    const filters = { payment_page_id: "ppg_1", payment_id: "pay_1", status: "paid", created: { gte: "2026-12-01T00:00:00Z", lt: "2026-12-11T00:00:00Z" }, expand: ["customer_pii"] };
    const all = await paymesh.paymentPageOrders.list(filters).toArray();
    expect(all.map((o) => o.id)).toEqual(["ppo_2", "ppo_1"]);
    expect(all[0]!.lines[0]!.quantity).toBe(2);
    expect(all[0]!.answers?.[0]?.value).toBe("M");
    for (const c of calls) {
      expect(c.url.pathname).toBe("/v1/payment_page_orders");
      const q = c.url.searchParams;
      expect([q.get("payment_page_id"), q.get("payment_id"), q.get("status")]).toEqual(["ppg_1", "pay_1", "paid"]);
      expect([q.get("created[gte]"), q.get("created[lt]")]).toEqual(["2026-12-01T00:00:00Z", "2026-12-11T00:00:00Z"]);
      expect(q.getAll("expand[]")).toEqual(["customer_pii"]);
    }
    expect(calls[0]!.url.searchParams.has("starting_after")).toBe(false);
    expect(calls[1]!.url.searchParams.get("starting_after")).toBe("ppo_2");
    const one = await paymesh.paymentPageOrders.retrieve("ppo_1", { expand: ["customer_pii"] });
    expect(one.customer?.email).toBe("asha@example.com");
    expect(calls[2]!.url.searchParams.getAll("expand[]")).toEqual(["customer_pii"]);
  });

  it("parses a payment page order with a discount, a page with allow_coupons and a coupon with applies_to", async () => {
    const { paymesh } = client([
      { status: 200, body: { id: "ppo_1", object: "payment_page_order", payment_page_id: "ppg_1", checkout_session_id: "cs_1", status: "paid", amount: 90000, currency: "INR", lines: [{ item_id: "ppi_1", name: "Ticket", unit_amount: 50000, quantity: 2, amount: 100000 }], discount: { coupon_id: "cpn_1", code: "FAIR10", amount: 10000 }, livemode: false, created_at: "2026-12-10T00:00:00.000Z" } },
      { status: 200, body: { id: "ppg_1", object: "payment_page", url: "https://pay.example/page/fair", slug: "fair", status: "active", title: "Fair", currency: "INR", items: [], customer_fields: {}, fields: [], allow_coupons: true, orders_paid: 0, amount_paid: 0, livemode: false, created_at: "2026-12-10T00:00:00.000Z", updated_at: "2026-12-10T00:00:00.000Z" } },
      { status: 200, body: { id: "cpn_1", object: "coupon", code: "FAIR10", name: "Fair", percent_off: 1000, duration: "once", times_redeemed: 0, active: true, applies_to: ["subscriptions", "payment_pages"], metadata: {}, livemode: false, created_at: "2026-12-10T00:00:00.000Z" } },
    ]);
    const order = await paymesh.paymentPageOrders.retrieve("ppo_1");
    expect(order.discount).toEqual({ coupon_id: "cpn_1", code: "FAIR10", amount: 10000 });
    expect(order.amount + order.discount!.amount).toBe(order.lines[0]!.amount);
    const page = await paymesh.paymentPages.retrieve("ppg_1");
    expect(page.allow_coupons).toBe(true);
    const coupon = await paymesh.coupons.retrieve("cpn_1");
    expect(coupon.applies_to).toEqual(["subscriptions", "payment_pages"]);
  });

  it("batches.list filters; batches.listRows auto-pages", async () => {
    const batch = { id: "bat_1", object: "batch", type: "refunds", status: "completed", total: 2, pending: 0, created: 1, failed: 1, skipped: 0, livemode: false, created_at: "2026-12-10T00:00:00.000Z", completed_at: "2026-12-10T00:01:00.000Z" };
    const { paymesh, calls } = client([
      { status: 200, body: { object: "list", data: [batch], has_more: false, next_cursor: "bat_1" } },
      { status: 200, body: { object: "list", data: [{ id: "batr_1", object: "batch_row", row_number: 1, status: "created", object_id: "rfd_1", payment_id: "pay_1" }], has_more: true, next_cursor: "batr_1" } },
      { status: 200, body: { object: "list", data: [{ id: "batr_2", object: "batch_row", row_number: 2, status: "failed", payment_id: "pay_2", error: { code: "refund_amount_exceeds", param: "amount", message: "too much" } }], has_more: false, next_cursor: "batr_2" } },
      { status: 200, body: { object: "list", data: [], has_more: false, next_cursor: null } },
    ]);
    const page = await paymesh.batches.list({ type: "refunds", status: "completed", limit: 5 });
    expect(page.data[0]!.failed).toBe(1);
    expect(calls[0]!.url.pathname).toBe("/v1/batches");
    expect(calls[0]!.url.search).toBe("?type=refunds&status=completed&limit=5");
    const rows = await paymesh.batches.listRows("bat_1").toArray();
    expect(rows.map((r) => r.row_number)).toEqual([1, 2]);
    expect(rows[0]!.object_id).toBe("rfd_1");
    expect(rows[1]!.error?.code).toBe("refund_amount_exceeds");
    expect(calls[1]!.url.pathname).toBe("/v1/batches/bat_1/rows");
    expect(calls[1]!.url.search).toBe("");
    expect(calls[2]!.url.pathname).toBe("/v1/batches/bat_1/rows");
    expect(calls[2]!.url.searchParams.get("starting_after")).toBe("batr_1");
    await paymesh.batches.listRows("bat_1", { status: "failed", limit: 100 });
    expect(calls[3]!.url.search).toBe("?status=failed&limit=100");
  });

  it("qrCodes.list filters and auto-pages; retrieve decodes every field", async () => {
    const code = (id: string, extra: Record<string, unknown> = {}) => ({ id, object: "qr_code", status: "active", usage: "multiple_use", amount: null, currency: "INR", name: "Counter 1", reference: "COUNTER-1", connection_id: "conn_1", provider: "sandbox", upi_uri: "upi://pay?pa=x", expires_at: null, payments_count: 2, amount_received: 50000, metadata: {}, livemode: false, created_at: "2026-12-14T00:00:00.000Z", updated_at: "2026-12-14T00:00:00.000Z", ...extra });
    const { paymesh, calls } = client([
      { status: 200, body: { object: "list", data: [code("qrc_2")], has_more: true, next_cursor: "qrc_2" } },
      { status: 200, body: { object: "list", data: [code("qrc_1")], has_more: false, next_cursor: "qrc_1" } },
      { status: 200, body: code("qrc_1", { status: "closed", usage: "single_use", amount: 25000, description: "Invoice 7", customer_id: "cus_1", image_url: "https://rzp.example/qr.png", svg: "<svg/>", expires_at: "2026-12-15T00:00:00.000Z", close_reason: "paid", closed_at: "2026-12-14T00:05:00.000Z", payments_count: 1, amount_received: 25000, metadata: { till: "1" } }) },
      { status: 200, body: code("qrc_3", { status: "failed", failure_message: "QR codes are not enabled" }) },
    ]);
    const all = await paymesh.qrCodes.list({ status: "active", usage: "multiple_use", reference: "COUNTER-1", limit: 1 }).toArray();
    expect(all.map((c) => c.id)).toEqual(["qrc_2", "qrc_1"]);
    expect(all[0]!.amount).toBeNull();
    expect(all[0]!.expires_at).toBeNull();
    expect(all[0]!.svg).toBeUndefined();
    expect(calls[0]!.method).toBe("GET");
    expect(calls[0]!.url.pathname).toBe("/v1/qr_codes");
    expect(calls[0]!.url.search).toBe("?status=active&usage=multiple_use&reference=COUNTER-1&limit=1");
    expect(calls[1]!.url.search).toBe("?status=active&usage=multiple_use&reference=COUNTER-1&limit=1&starting_after=qrc_2");
    expect(calls[0]!.headers["idempotency-key"]).toBeUndefined();
    const one = await paymesh.qrCodes.retrieve("qrc_1");
    expect(one.object).toBe("qr_code");
    expect([one.status, one.usage, one.amount, one.close_reason]).toEqual(["closed", "single_use", 25000, "paid"]);
    expect([one.svg, one.image_url, one.upi_uri]).toEqual(["<svg/>", "https://rzp.example/qr.png", "upi://pay?pa=x"]);
    expect([one.payments_count, one.amount_received, one.closed_at]).toEqual([1, 25000, "2026-12-14T00:05:00.000Z"]);
    expect(one.metadata).toEqual({ till: "1" });
    const failed = await paymesh.qrCodes.retrieve("qrc_3");
    expect(failed.failure_message).toBe("QR codes are not enabled");
  });

  it("qrCodes send an Idempotency-Key on every write", async () => {
    const { paymesh, calls } = client([{ status: 200, body: { id: "qrc_1" } }]);
    await paymesh.qrCodes.create({ currency: "INR" });
    await paymesh.qrCodes.create({ currency: "INR" }, { idempotencyKey: "qr-1" });
    await paymesh.qrCodes.close("qrc_1");
    await paymesh.qrCodes.testPayment("qrc_1", { amount: 100 }, { idempotencyKey: "pay-qr-1" });
    const keys = calls.map((c) => c.headers["idempotency-key"]);
    expect(keys[1]).toBe("qr-1");
    expect(keys[3]).toBe("pay-qr-1");
    for (const i of [0, 2]) expect(keys[i]).toMatch(UUID_V4);
  });

  it("filters payments by qr_code_id and decodes Payment.qr_code_id", async () => {
    const { paymesh, calls } = client([{ status: 200, body: { object: "list", data: [{ ...payment, qr_code_id: "qrc_1" }], has_more: false, next_cursor: null } }]);
    const page = await paymesh.payments.list({ qr_code_id: "qrc_1" });
    expect(calls[0]!.url.pathname).toBe("/v1/payments");
    expect(calls[0]!.url.search).toBe("?qr_code_id=qrc_1");
    expect(page.data[0]!.qr_code_id).toBe("qrc_1");
  });

  it("virtualAccounts.list filters and auto-pages; retrieve decodes every field", async () => {
    const account = (id: string, extra: Record<string, unknown> = {}) => ({ id, object: "virtual_account", status: "active", receivers: ["bank_account"], bank_account: { account_number: "1112220061746877", ifsc: "RATN0VAAPIS" }, currency: "INR", connection_id: "conn_1", provider: "sandbox", expires_at: null, payments_count: 2, amount_received: 50000, metadata: {}, livemode: false, created_at: "2026-12-14T00:00:00.000Z", updated_at: "2026-12-14T00:00:00.000Z", ...extra });
    const { paymesh, calls } = client([
      { status: 200, body: { object: "list", data: [account("vacc_2")], has_more: true, next_cursor: "vacc_2" } },
      { status: 200, body: { object: "list", data: [account("vacc_1")], has_more: false, next_cursor: "vacc_1" } },
      { status: 200, body: account("vacc_1", { status: "closed", receivers: ["bank_account", "vpa"], bank_account: { account_number: "1112220061746877", ifsc: "RATN0VAAPIS", bank_name: "RBL Bank", beneficiary_name: "Acme Traders" }, vpa: "rpy.payto00000468657501@icici", name: "Acme Traders", description: "Invoices", reference: "ACME-2026", customer_id: "cus_1", expires_at: "2027-01-31T00:00:00.000Z", close_reason: "idle", closed_at: "2026-12-15T00:00:00.000Z", payments_count: 3, amount_received: 2600000, metadata: { region: "west" } }) },
      { status: 200, body: account("vacc_3", { status: "failed", receivers: ["vpa"], bank_account: undefined, failure_message: "Smart Collect is not enabled" }) },
    ]);
    const all = await paymesh.virtualAccounts.list({ status: "active", customer_id: "cus_1", reference: "ACME-2026", limit: 1 }).toArray();
    expect(all.map((a) => a.id)).toEqual(["vacc_2", "vacc_1"]);
    expect(all[0]!.expires_at).toBeNull();
    expect(all[0]!.bank_account?.ifsc).toBe("RATN0VAAPIS");
    expect(calls[0]!.method).toBe("GET");
    expect(calls[0]!.url.pathname).toBe("/v1/virtual_accounts");
    expect(calls[0]!.url.search).toBe("?status=active&customer_id=cus_1&reference=ACME-2026&limit=1");
    expect(calls[1]!.url.search).toBe("?status=active&customer_id=cus_1&reference=ACME-2026&limit=1&starting_after=vacc_2");
    expect(calls[0]!.headers["idempotency-key"]).toBeUndefined();
    const one = await paymesh.virtualAccounts.retrieve("vacc_1");
    expect(one.object).toBe("virtual_account");
    expect([one.status, one.receivers, one.vpa, one.close_reason]).toEqual(["closed", ["bank_account", "vpa"], "rpy.payto00000468657501@icici", "idle"]);
    expect(one.bank_account).toEqual({ account_number: "1112220061746877", ifsc: "RATN0VAAPIS", bank_name: "RBL Bank", beneficiary_name: "Acme Traders" });
    expect([one.name, one.description, one.reference, one.customer_id, one.connection_id, one.provider]).toEqual(["Acme Traders", "Invoices", "ACME-2026", "cus_1", "conn_1", "sandbox"]);
    expect([one.payments_count, one.amount_received, one.expires_at, one.closed_at]).toEqual([3, 2600000, "2027-01-31T00:00:00.000Z", "2026-12-15T00:00:00.000Z"]);
    expect([one.metadata, one.livemode, one.currency]).toEqual([{ region: "west" }, false, "INR"]);
    const failed = await paymesh.virtualAccounts.retrieve("vacc_3");
    expect(failed.failure_message).toBe("Smart Collect is not enabled");
    expect(failed.bank_account).toBeUndefined();
  });

  it("virtualAccounts send an Idempotency-Key on every write", async () => {
    const { paymesh, calls } = client([{ status: 200, body: { id: "vacc_1" } }]);
    await paymesh.virtualAccounts.create({ customer_id: "cus_1" });
    await paymesh.virtualAccounts.create({ customer_id: "cus_1" }, { idempotencyKey: "va-1" });
    await paymesh.virtualAccounts.close("vacc_1");
    await paymesh.virtualAccounts.testTransfer("vacc_1", { amount: 100 }, { idempotencyKey: "credit-1" });
    await paymesh.virtualAccounts.testTransfer("vacc_1", { amount: 100 });
    const keys = calls.map((c) => c.headers["idempotency-key"]);
    expect(keys[1]).toBe("va-1");
    expect(keys[3]).toBe("credit-1");
    for (const i of [0, 2, 4]) expect(keys[i]).toMatch(UUID_V4);
  });

  it("transferRecipients.list filters and auto-pages; retrieve decodes every field", async () => {
    const recipient = (id: string, extra: Record<string, unknown> = {}) => ({ id, object: "transfer_recipient", connection_id: "conn_1", provider_account_id: "acc_GRWKk7qQsLnDjX", name: "Seller A", status: "active", metadata: {}, livemode: false, created_at: "2026-12-14T00:00:00.000Z", updated_at: "2026-12-14T00:00:00.000Z", ...extra });
    const { paymesh, calls } = client([
      { status: 200, body: { object: "list", data: [recipient("trcp_2")], has_more: true, next_cursor: "trcp_2" } },
      { status: 200, body: { object: "list", data: [recipient("trcp_1")], has_more: false, next_cursor: null } },
      { status: 200, body: recipient("trcp_1", { status: "disabled", reference: "seller-a", metadata: { tier: "gold" }, livemode: true, updated_at: "2026-12-15T00:00:00.000Z" }) },
    ]);
    const all = await paymesh.transferRecipients.list({ status: "active", reference: "seller-a", limit: 1 }).toArray();
    expect(all.map((r) => r.id)).toEqual(["trcp_2", "trcp_1"]);
    expect(all[0]!.reference).toBeUndefined();
    expect(calls[0]!.method).toBe("GET");
    expect(calls[0]!.url.pathname).toBe("/v1/transfer_recipients");
    expect(calls[0]!.url.search).toBe("?status=active&reference=seller-a&limit=1");
    expect(calls[1]!.url.search).toBe("?status=active&reference=seller-a&limit=1&starting_after=trcp_2");
    expect(calls[0]!.headers["idempotency-key"]).toBeUndefined();
    const one = await paymesh.transferRecipients.retrieve("trcp_1");
    expect(one.object).toBe("transfer_recipient");
    expect([one.id, one.connection_id, one.provider_account_id, one.name, one.reference, one.status]).toEqual(["trcp_1", "conn_1", "acc_GRWKk7qQsLnDjX", "Seller A", "seller-a", "disabled"]);
    expect([one.metadata, one.livemode, one.created_at, one.updated_at]).toEqual([{ tier: "gold" }, true, "2026-12-14T00:00:00.000Z", "2026-12-15T00:00:00.000Z"]);
  });

  it("transfers.create returns the list; list filters and auto-pages; retrieve and reversals decode every field", async () => {
    const transfer = (id: string, extra: Record<string, unknown> = {}) => ({ id, object: "transfer", payment_id: "pay_1", recipient_id: "trcp_1", amount: 60000, currency: "INR", status: "processed", amount_reversed: 0, on_hold: false, hold_until: null, metadata: {}, livemode: false, created_at: "2026-12-14T00:00:00.000Z", ...extra });
    const reversal = (id: string, extra: Record<string, unknown> = {}) => ({ id, object: "transfer_reversal", transfer_id: "xfr_1", amount: 20000, status: "succeeded", livemode: false, created_at: "2026-12-15T00:00:00.000Z", ...extra });
    const { paymesh, calls } = client([
      { status: 201, body: { object: "list", data: [transfer("xfr_1", { status: "pending" }), transfer("xfr_2", { recipient_id: "trcp_2", amount: 30000, status: "creating", on_hold: true, hold_until: "2027-01-31T00:00:00.000Z" })], has_more: false, next_cursor: null } },
      { status: 200, body: { object: "list", data: [transfer("xfr_2")], has_more: true, next_cursor: "xfr_2" } },
      { status: 200, body: { object: "list", data: [transfer("xfr_1")], has_more: false, next_cursor: null } },
      { status: 200, body: transfer("xfr_1", { status: "partially_reversed", amount_reversed: 20000, on_hold: true, hold_until: "2027-01-31T00:00:00.000Z", settlement_status: "on_hold", description: "Order 1042", metadata: { order: "1042" }, livemode: true, processed_at: "2026-12-14T00:01:00.000Z" }) },
      { status: 200, body: transfer("xfr_3", { status: "failed", failure_code: "provider_unconfirmed", failure_message: "The provider never confirmed the transfer" }) },
      { status: 200, body: { object: "list", data: [reversal("xfrv_1"), reversal("xfrv_2", { amount: 5000, status: "failed", failure_message: "Insufficient balance" })], has_more: false, next_cursor: null } },
      { status: 201, body: reversal("xfrv_3", { status: "creating" }) },
    ]);
    const created = await paymesh.transfers.create("pay_1", { transfers: [{ recipient_id: "trcp_1", amount: 60000 }, { recipient_id: "trcp_2", amount: 30000, on_hold: true }] });
    expect(created.object).toBe("list");
    expect(created.data.map((t) => [t.id, t.status, t.on_hold, t.hold_until])).toEqual([["xfr_1", "pending", false, null], ["xfr_2", "creating", true, "2027-01-31T00:00:00.000Z"]]);
    expect([created.has_more, created.next_cursor]).toEqual([false, null]);
    expect(calls[0]!.headers["idempotency-key"]).toMatch(UUID_V4);

    const all = await paymesh.transfers.list({ payment_id: "pay_1", recipient_id: "trcp_1", status: "processed", limit: 1 }).toArray();
    expect(all.map((t) => t.id)).toEqual(["xfr_2", "xfr_1"]);
    expect(calls[1]!.method).toBe("GET");
    expect(calls[1]!.url.pathname).toBe("/v1/transfers");
    expect(calls[1]!.url.search).toBe("?payment_id=pay_1&recipient_id=trcp_1&status=processed&limit=1");
    expect(calls[2]!.url.search).toBe("?payment_id=pay_1&recipient_id=trcp_1&status=processed&limit=1&starting_after=xfr_2");
    expect(calls[1]!.headers["idempotency-key"]).toBeUndefined();

    const one = await paymesh.transfers.retrieve("xfr_1");
    expect(one.object).toBe("transfer");
    expect([one.id, one.payment_id, one.recipient_id, one.amount, one.currency, one.status, one.amount_reversed]).toEqual(["xfr_1", "pay_1", "trcp_1", 60000, "INR", "partially_reversed", 20000]);
    expect([one.on_hold, one.hold_until, one.settlement_status, one.description, one.metadata]).toEqual([true, "2027-01-31T00:00:00.000Z", "on_hold", "Order 1042", { order: "1042" }]);
    expect([one.livemode, one.created_at, one.processed_at, one.failure_code]).toEqual([true, "2026-12-14T00:00:00.000Z", "2026-12-14T00:01:00.000Z", undefined]);
    const failed = await paymesh.transfers.retrieve("xfr_3");
    expect([failed.failure_code, failed.failure_message, failed.processed_at]).toEqual(["provider_unconfirmed", "The provider never confirmed the transfer", undefined]);

    const reversals = await paymesh.transfers.listReversals("xfr_1");
    expect(calls[5]!.method).toBe("GET");
    expect(calls[5]!.url.pathname).toBe("/v1/transfers/xfr_1/reversals");
    expect(calls[5]!.url.search).toBe("");
    expect(reversals.data.map((r) => [r.id, r.object, r.transfer_id, r.amount, r.status, r.failure_message, r.livemode, r.created_at])).toEqual([
      ["xfrv_1", "transfer_reversal", "xfr_1", 20000, "succeeded", undefined, false, "2026-12-15T00:00:00.000Z"],
      ["xfrv_2", "transfer_reversal", "xfr_1", 5000, "failed", "Insufficient balance", false, "2026-12-15T00:00:00.000Z"],
    ]);
    expect(reversals.hasNextPage()).toBe(false);
    const r = await paymesh.transfers.reverse("xfr_1", { amount: 20000 });
    expect([r.id, r.status]).toEqual(["xfrv_3", "creating"]);
  });

  it("sends percentages of a split plan as JSON numbers", async () => {
    const { paymesh, calls } = client([{ status: 201, body: payment }]);
    await paymesh.payments.create({ amount: 100000, currency: "INR", order_id: "o", transfers: [{ recipient_id: "trcp_1", percent: 12.5 }, { recipient_id: "trcp_2", percent: 100 }] });
    expect(calls[0]!.body).toContain('"transfers":[{"recipient_id":"trcp_1","percent":12.5},{"recipient_id":"trcp_2","percent":100}]');
  });

  it("transfers.retrievePlan decodes the plan; sessions and links decode their plans", async () => {
    const plan = { object: "transfer_plan", payment_id: "pay_1", status: "done", transfers: [{ recipient_id: "trcp_1", percent: 87.5, description: "Seller share" }, { recipient_id: "trcp_2", amount: 2000, on_hold: true, hold_days: 7 }], transfer_ids: ["xfr_1", "xfr_2"], livemode: false, created_at: "2026-12-14T00:00:00.000Z", updated_at: "2026-12-14T00:01:00.000Z" };
    const { paymesh, calls } = client([
      { status: 200, body: plan },
      { status: 200, body: { ...plan, status: "failed", transfer_ids: [], failure_message: "The recipient trcp_2 is disabled" } },
      { status: 200, body: { id: "cs_1", object: "checkout_session", status: "open", amount: 100000, currency: "INR", order_id: "o", allowed_methods: [], method_order: [], url: "https://pay/cs_1", return_url: "https://m/r", ui: {}, expires_at: "2026-12-15T00:00:00.000Z", created_at: "2026-12-14T00:00:00.000Z", livemode: false, transfers: [{ recipient_id: "trcp_1", percent: 12.5 }] } },
      { status: 200, body: { id: "plink_1", object: "payment_link", url: "https://pay/l/1", amount: 50000, currency: "INR", status: "active", use_count: 0, created_at: "2026-12-14T00:00:00.000Z", livemode: false, transfers: [{ recipient_id: "trcp_1", amount: 40000 }] } },
    ]);
    const done = await paymesh.transfers.retrievePlan("pay_1");
    expect(calls[0]!.method).toBe("GET");
    expect(calls[0]!.url.pathname).toBe("/v1/payments/pay_1/transfer_plan");
    expect([done.object, done.payment_id, done.status, done.transfer_ids, done.failure_message, done.livemode, done.created_at, done.updated_at]).toEqual(["transfer_plan", "pay_1", "done", ["xfr_1", "xfr_2"], undefined, false, "2026-12-14T00:00:00.000Z", "2026-12-14T00:01:00.000Z"]);
    expect(done.transfers.map((t) => [t.recipient_id, t.amount, t.percent, t.on_hold, t.hold_days, t.description])).toEqual([
      ["trcp_1", undefined, 87.5, undefined, undefined, "Seller share"],
      ["trcp_2", 2000, undefined, true, 7, undefined],
    ]);
    const failed = await paymesh.transfers.retrievePlan("pay_1");
    expect([failed.status, failed.transfer_ids, failed.failure_message]).toEqual(["failed", [], "The recipient trcp_2 is disabled"]);
    const session = await paymesh.checkout.sessions.retrieve("cs_1");
    expect(session.transfers).toEqual([{ recipient_id: "trcp_1", percent: 12.5 }]);
    const link = await paymesh.paymentLinks.retrieve("plink_1");
    expect(link.transfers).toEqual([{ recipient_id: "trcp_1", amount: 40000 }]);
  });

  it("subscriptions, payment pages and mandate debits carry split plans; null ends one", async () => {
    const transfers = [{ recipient_id: "trcp_1", percent: 87.5 }];
    const sub = { id: "sub_1", object: "subscription", transfers };
    const page = { id: "ppage_1", object: "payment_page", transfers };
    const { paymesh, calls } = client([
      { status: 201, body: sub }, { status: 200, body: { ...sub, transfers: undefined } }, { status: 201, body: payment },
      { status: 201, body: page }, { status: 200, body: { ...page, transfers: undefined } },
    ]);
    expect((await paymesh.subscriptions.create({ customer_id: "cus_1", plan_id: "plan_1", mandate_id: "mdt_1", transfers })).transfers).toEqual(transfers);
    expect((await paymesh.subscriptions.update("sub_1", { transfers: null })).transfers).toBeUndefined();
    await paymesh.mandates.createExecution("mdt_1", { amount: 50000, order_id: "o", transfers: [{ recipient_id: "trcp_1", amount: 2000 }] });
    expect((await paymesh.paymentPages.create({ title: "T", currency: "INR", items: [{ name: "A", amount: 100 }], transfers })).transfers).toEqual(transfers);
    expect((await paymesh.paymentPages.update("ppage_1", { transfers: null })).transfers).toBeUndefined();
    expect(calls.map((c) => [c.method, c.url.pathname, JSON.parse(c.body!).transfers])).toEqual([
      ["POST", "/v1/subscriptions", transfers],
      ["PATCH", "/v1/subscriptions/sub_1", null],
      ["POST", "/v1/mandates/mdt_1/executions", [{ recipient_id: "trcp_1", amount: 2000 }]],
      ["POST", "/v1/payment_pages", transfers],
      ["PATCH", "/v1/payment_pages/ppage_1", null],
    ]);
  });

  it("refunds.transferReversal decodes how a refund took transfers back; reversals carry refund_id", async () => {
    const rtr = { object: "refund_transfer_reversal", refund_id: "rfd_1", payment_id: "pay_1", status: "done", reversal_ids: ["xfrv_1", "xfrv_2"], livemode: false, created_at: "2026-12-14T00:00:00.000Z", updated_at: "2026-12-14T00:01:00.000Z" };
    const { paymesh, calls } = client([
      { status: 200, body: rtr },
      { status: 200, body: { ...rtr, status: "failed", reversal_ids: ["xfrv_1"], failure_message: "Insufficient balance at the recipient" } },
      { status: 200, body: { object: "list", data: [{ id: "xfrv_1", object: "transfer_reversal", transfer_id: "xfr_1", amount: 15000, status: "succeeded", refund_id: "rfd_1", livemode: false, created_at: "2026-12-14T00:01:00.000Z" }], has_more: false, next_cursor: null } },
    ]);
    const done = await paymesh.refunds.transferReversal("rfd_1");
    expect(calls[0]!.method).toBe("GET");
    expect(calls[0]!.url.pathname).toBe("/v1/refunds/rfd_1/transfer_reversal");
    expect(calls[0]!.headers["idempotency-key"]).toBeUndefined();
    expect([done.object, done.refund_id, done.payment_id, done.status, done.reversal_ids, done.failure_message, done.livemode, done.created_at, done.updated_at]).toEqual(["refund_transfer_reversal", "rfd_1", "pay_1", "done", ["xfrv_1", "xfrv_2"], undefined, false, "2026-12-14T00:00:00.000Z", "2026-12-14T00:01:00.000Z"]);
    const failed = await paymesh.refunds.transferReversal("rfd_1");
    expect([failed.status, failed.reversal_ids, failed.failure_message]).toEqual(["failed", ["xfrv_1"], "Insufficient balance at the recipient"]);
    const reversals = await paymesh.transfers.listReversals("xfr_1");
    expect(reversals.data.map((r) => [r.id, r.refund_id])).toEqual([["xfrv_1", "rfd_1"]]);
  });

  it("transfer recipients and transfers send an Idempotency-Key on every write", async () => {
    const { paymesh, calls } = client([{ status: 200, body: { id: "x" } }]);
    await paymesh.transferRecipients.create({ provider_account_id: "acc_1", name: "A" });
    await paymesh.transferRecipients.create({ provider_account_id: "acc_1", name: "A" }, { idempotencyKey: "rcp-1" });
    await paymesh.transferRecipients.update("trcp_1", { status: "disabled" });
    await paymesh.transferRecipients.update("trcp_1", { status: "active" }, { idempotencyKey: "rcp-2" });
    await paymesh.transfers.create("pay_1", { transfers: [{ recipient_id: "trcp_1", amount: 100 }] });
    await paymesh.transfers.create("pay_1", { transfers: [{ recipient_id: "trcp_1", amount: 100 }] }, { idempotencyKey: "split-1" });
    await paymesh.transfers.reverse("xfr_1");
    await paymesh.transfers.reverse("xfr_1", { amount: 1 }, { idempotencyKey: "rev-1" });
    await paymesh.transfers.hold("xfr_1");
    await paymesh.transfers.hold("xfr_1", undefined, { idempotencyKey: "hold-1" });
    await paymesh.transfers.release("xfr_1");
    await paymesh.transfers.release("xfr_1", { idempotencyKey: "rel-1" });
    const keys = calls.map((c) => c.headers["idempotency-key"]);
    expect([keys[1], keys[3], keys[5], keys[7], keys[9], keys[11]]).toEqual(["rcp-1", "rcp-2", "split-1", "rev-1", "hold-1", "rel-1"]);
    for (const i of [0, 2, 4, 6, 8, 10]) expect(keys[i]).toMatch(UUID_V4);
    expect(calls.map((c) => c.method)).toEqual(["POST", "POST", "PATCH", "PATCH", "POST", "POST", "POST", "POST", "POST", "POST", "POST", "POST"]);
  });

  it("filters payments by virtual_account_id and decodes the bank transfer", async () => {
    const credit = { ...payment, virtual_account_id: "vacc_1", payment_method: { type: "bank_transfer", details: { bank_transfer: { mode: "IMPS", payer_account_last4: "1234", payer_ifsc: "HDFC0000001" }, transfer_mode: "IMPS", payer_account_last4: "1234", payer_ifsc: "HDFC0000001" } } };
    const { paymesh, calls } = client([{ status: 200, body: { object: "list", data: [credit], has_more: false, next_cursor: null } }]);
    const page = await paymesh.payments.list({ virtual_account_id: "vacc_1" });
    expect(calls[0]!.method).toBe("GET");
    expect(calls[0]!.url.pathname).toBe("/v1/payments");
    expect(calls[0]!.url.search).toBe("?virtual_account_id=vacc_1");
    const p = page.data[0]!;
    expect(p.virtual_account_id).toBe("vacc_1");
    expect(p.payment_method?.details?.bank_transfer).toEqual({ mode: "IMPS", payer_account_last4: "1234", payer_ifsc: "HDFC0000001" });
    expect([p.payment_method?.details?.transfer_mode, p.payment_method?.details?.payer_account_last4, p.payment_method?.details?.payer_ifsc]).toEqual(["IMPS", "1234", "HDFC0000001"]);
  });

  it("customers.exportData creates a customer data export", async () => {
    const created = { id: "exp_1", object: "export", objects: ["customer_data"], format: "json", from: "1970-01-01T00:00:00.000Z", to: "2026-12-10T00:00:00.000Z", status: "queued", pii_included: true, filters: { customer_id: "cus_1" }, livemode: false, created_at: "2026-12-10T00:00:00.000Z" };
    const { paymesh, calls } = client([{ status: 201, body: created }]);
    const e = await paymesh.customers.exportData("cus_1");
    expect(calls[0]!.method).toBe("POST");
    expect(calls[0]!.url.pathname).toBe("/v1/customers/cus_1/data_export");
    expect(JSON.parse(calls[0]!.body!)).toEqual({});
    expect(calls[0]!.headers["idempotency-key"]).toBeTruthy();
    expect(e.objects).toEqual(["customer_data"]);
    expect(e.format).toBe("json");
    expect(e.filters?.customer_id).toBe("cus_1");
    expect(e.status).toBe("queued");
  });

  it("subscriptions.previewPlanChange sends plan_id and returns the lines", async () => {
    const preview = { object: "plan_change_preview", plan_id: "plan_2", proration: [{ description: "Unused time on Gold", amount: -24145 }, { description: "Remaining time on Platinum", amount: 38710 }], proration_amount: 14565, next_payment_amount: 94565, currency: "INR" };
    const { paymesh, calls } = client([{ status: 200, body: preview }]);
    const p = await paymesh.subscriptions.previewPlanChange("sub_1", { plan_id: "plan_2" });
    expect(calls[0]!.method).toBe("GET");
    expect(calls[0]!.url.pathname).toBe("/v1/subscriptions/sub_1/plan_change_preview");
    expect(calls[0]!.url.searchParams.get("plan_id")).toBe("plan_2");
    expect(p.proration[0]!.amount).toBe(-24145);
    expect(p.next_payment_amount).toBe(94565);
  });

  it("admin.analytics.subscriptionMetrics sends the filters and decodes negative churn and null rates", async () => {
    const period = {
      start: "2026-11-30T18:30:00Z", end: "2026-12-07T18:30:00Z", mrr_start: 0, mrr_end: 250000,
      new: 300000, expansion: 10000, reactivation: 5000, contraction: -15000, churn: -50000, net_new: 250000,
      subscriptions_start: 0, subscriptions_end: 3, new_subscriptions: 4, churned_subscriptions: 1,
      subscription_churn_rate: null, revenue_churn_rate: null,
    };
    const metrics = {
      object: "subscription_metrics", currency: "INR", timezone: "Asia/Kolkata", interval: "week",
      from: "2026-11-30T18:30:00Z", to: "2026-12-14T18:30:00Z",
      current: { mrr: 200000, arr: 2400000, subscriptions: 2, customers: 2, arpu: 100000 },
      periods: [period, { ...period, start: period.end, end: "2026-12-14T18:30:00Z", mrr_start: 250000, mrr_end: 200000, new: 0, expansion: 0, reactivation: 0, contraction: 0, net_new: -50000, subscriptions_start: 3, subscriptions_end: 2, new_subscriptions: 0, subscription_churn_rate: 0.3333, revenue_churn_rate: 0.2 }],
    };
    const { paymesh, calls } = client([{ status: 200, body: metrics }]);
    const m = await paymesh.admin.analytics.subscriptionMetrics({ interval: "week", currency: "INR", from: "2026-12-01T00:00:00Z", to: "2026-12-10T00:00:00Z" });
    const c = calls[0]!;
    expect(c.method).toBe("GET");
    expect(c.url.pathname).toBe("/v1/admin/analytics/subscriptions");
    expect(Object.fromEntries(c.url.searchParams)).toEqual({ interval: "week", currency: "INR", from: "2026-12-01T00:00:00Z", to: "2026-12-10T00:00:00Z" });
    expect(c.headers["idempotency-key"]).toBeUndefined();
    expect(m.current.arr).toBe(2400000);
    expect(m.periods[0]!.churn).toBe(-50000);
    expect(m.periods[0]!.contraction).toBe(-15000);
    expect(m.periods[0]!.subscription_churn_rate).toBeNull();
    expect(m.periods[0]!.revenue_churn_rate).toBeNull();
    expect(m.periods[1]!.subscription_churn_rate).toBe(0.3333);
    expect(m.periods[1]!.revenue_churn_rate).toBe(0.2);
  });

  it("admin.analytics.listMrrMovements filters and auto-pages", async () => {
    const movement = (id: string) => ({
      id, object: "mrr_movement", subscription_id: "sub_1", customer_id: "cus_1", plan_id: "plan_1", currency: "INR",
      kind: "churn", mrr_delta: -50000, mrr_after: 0, subscriber_delta: -1, status: "cancelled", occurred_at: "2026-12-08T10:00:00Z", livemode: false,
    });
    const { paymesh, calls } = client([
      { status: 200, body: { object: "list", data: [movement("mrrm_2")], has_more: true, next_cursor: "mrrm_2" } },
      { status: 200, body: { object: "list", data: [movement("mrrm_1")], has_more: false, next_cursor: null } },
    ]);
    const all = await paymesh.admin.analytics.listMrrMovements({ limit: 1, kind: "churn", currency: "INR", subscription_id: "sub_1", from: "2026-12-01T00:00:00Z" }).toArray();
    expect(all.map((m) => m.id)).toEqual(["mrrm_2", "mrrm_1"]);
    expect(all[0]!.mrr_delta).toBe(-50000);
    expect(all[0]!.subscriber_delta).toBe(-1);
    expect(calls).toHaveLength(2);
    for (const c of calls) {
      expect(c.url.pathname).toBe("/v1/admin/analytics/subscriptions/movements");
      expect(c.url.searchParams.get("kind")).toBe("churn");
      expect(c.url.searchParams.get("currency")).toBe("INR");
      expect(c.url.searchParams.get("subscription_id")).toBe("sub_1");
      expect(c.url.searchParams.get("from")).toBe("2026-12-01T00:00:00Z");
      expect(c.url.searchParams.get("limit")).toBe("1");
    }
    expect(calls[0]!.url.searchParams.get("starting_after")).toBeNull();
    expect(calls[1]!.url.searchParams.get("starting_after")).toBe("mrrm_2");
  });

  it("admin.analytics.revenue sends the filters and decodes null changes", async () => {
    const kpis = {
      payments: 10, succeeded: 8, failed: 2, success_rate: 0.8, gross_volume: 800000, average_order_value: 100000,
      refunds: 1, refunded_amount: 50000, refund_rate: 0.0625, disputes: 1, disputed_amount: 100000, disputes_lost_amount: 100000,
      dispute_rate: 0.125, net_volume: 650000, fees_reported: 16000, estimated_fees: 18000, customers: 5,
    };
    const revenue = {
      object: "analytics_revenue", currency: "INR", timezone: "Asia/Kolkata", interval: "week",
      from: "2026-11-30T18:30:00.000Z", to: "2026-12-07T18:30:00.000Z",
      current: kpis, previous: { ...kpis, payments: 0, succeeded: 0, gross_volume: 0, customers: 0 },
      change: { gross_volume: null, net_volume: null, succeeded: null, average_order_value: null, customers: null, success_rate: 0.8, refund_rate: 0.0625, dispute_rate: 0.125 },
      periods: [{ start: "2026-11-30T18:30:00.000Z", end: "2026-12-07T18:30:00.000Z", payments: 10, succeeded: 8, success_rate: 0.8, gross_volume: 800000, refunded_amount: 50000, disputes_lost_amount: 100000, net_volume: 650000, average_order_value: 100000 }],
      label: "PayMesh records, not bank settlement, until reconciled.",
    };
    const { paymesh, calls } = client([{ status: 200, body: revenue }]);
    const r = await paymesh.admin.analytics.revenue({ interval: "week", currency: "INR", from: "2026-12-01T00:00:00Z", to: "2026-12-08T00:00:00Z" });
    const c = calls[0]!;
    expect(c.method).toBe("GET");
    expect(c.url.pathname).toBe("/v1/admin/analytics/revenue");
    expect(Object.fromEntries(c.url.searchParams)).toEqual({ interval: "week", currency: "INR", from: "2026-12-01T00:00:00Z", to: "2026-12-08T00:00:00Z" });
    expect(c.headers["idempotency-key"]).toBeUndefined();
    expect(r.current.net_volume).toBe(650000);
    expect(r.change.gross_volume).toBeNull();
    expect(r.change.success_rate).toBe(0.8);
    expect(r.periods[0]!.disputes_lost_amount).toBe(100000);
    expect(r.label).toContain("PayMesh records");
  });

  it("admin.analytics.breakdown sends the dimension and limit and decodes other", async () => {
    const row = (key: string, extra: Record<string, unknown> = {}) => ({
      key, payments: 4, succeeded: 3, failed: 1, success_rate: 0.75, gross_volume: 300000, failed_amount: 100000,
      average_order_value: 100000, payment_share: 0.4, volume_share: 0.5, ...extra,
    });
    const breakdown = {
      object: "analytics_breakdown", dimension: "connection", currency: "INR", timezone: "Asia/Kolkata",
      from: "2026-11-10T00:00:00.000Z", to: "2026-12-10T00:00:00.000Z",
      rows: [row("conn_1", { label: "Razorpay live", provider: "razorpay" })], other: row(""), label: "PayMesh records",
    };
    const { paymesh, calls } = client([{ status: 200, body: breakdown }, { status: 200, body: { ...breakdown, dimension: "method", rows: [row("upi")], other: undefined } }]);
    const b = await paymesh.admin.analytics.breakdown({ dimension: "connection", currency: "INR", limit: 1 });
    expect(calls[0]!.url.pathname).toBe("/v1/admin/analytics/breakdown");
    expect(Object.fromEntries(calls[0]!.url.searchParams)).toEqual({ dimension: "connection", currency: "INR", limit: "1" });
    expect(b.rows[0]!.label).toBe("Razorpay live");
    expect(b.rows[0]!.provider).toBe("razorpay");
    expect(b.other?.key).toBe("");
    const m = await paymesh.admin.analytics.breakdown({ dimension: "method" });
    expect(m.rows[0]!.label).toBeUndefined();
    expect(m.other).toBeUndefined();
  });

  it("admin.analytics.customers and funnel send the filters and decode the response", async () => {
    const customers = {
      object: "analytics_customers", currency: "INR", timezone: "Asia/Kolkata", from: "2026-11-10T00:00:00.000Z", to: "2026-12-10T00:00:00.000Z",
      paying_customers: 3, new_customers: 2, returning_customers: 1, repeat_customers: 1, repeat_rate: 0.3333, customers_created: 4,
      revenue_per_customer: 150000, payments_per_customer: 1.5, average_lifetime_value: 200000,
      guest_payments: 2, guest_volume: 40000, customer_volume: 450000,
      top_customers: [
        { customer_id: "cus_1", reference: "USR-1", payments: 2, gross_volume: 300000, lifetime_value: 400000, first_paid_at: "2026-10-01T00:00:00.000Z", last_paid_at: "2026-12-09T00:00:00.000Z" },
        { customer_id: "cus_2", payments: 1, gross_volume: 100000, lifetime_value: 100000, first_paid_at: "2026-12-01T00:00:00.000Z", last_paid_at: "2026-12-01T00:00:00.000Z" },
      ],
      label: "PayMesh records",
    };
    const step = (s: string, count: number, rate: number) => ({ step: s, count, rate });
    const funnel = {
      object: "analytics_funnel", from: "2026-11-10T00:00:00.000Z", to: "2026-12-10T00:00:00.000Z",
      checkout: [step("created", 10, 1), step("payment_started", 6, 0.6), step("completed", 5, 0.5)], checkout_closed: 3,
      payments: [step("created", 20, 1), step("reached_provider", 18, 0.9), step("succeeded", 15, 0.75)],
      failed: 2, abandoned: 1, pending: 0, recovered_by_retry: 2,
      payment_links: [step("created", 4, 1), step("paid", 2, 0.5), step("completed", 1, 0.25)], label: "PayMesh records",
    };
    const { paymesh, calls } = client([{ status: 200, body: customers }, { status: 200, body: funnel }]);
    const cu = await paymesh.admin.analytics.customers({ currency: "INR", limit: 2, from: "2026-11-10T00:00:00Z" });
    expect(calls[0]!.url.pathname).toBe("/v1/admin/analytics/customers");
    expect(Object.fromEntries(calls[0]!.url.searchParams)).toEqual({ currency: "INR", limit: "2", from: "2026-11-10T00:00:00Z" });
    expect(cu.payments_per_customer).toBe(1.5);
    expect(cu.top_customers[0]!.reference).toBe("USR-1");
    expect(cu.top_customers[1]!.reference).toBeUndefined();
    const f = await paymesh.admin.analytics.funnel({ from: "2026-11-10T00:00:00Z", to: "2026-12-10T00:00:00Z" });
    expect(calls[1]!.method).toBe("GET");
    expect(calls[1]!.url.pathname).toBe("/v1/admin/analytics/funnel");
    expect(Object.fromEntries(calls[1]!.url.searchParams)).toEqual({ from: "2026-11-10T00:00:00Z", to: "2026-12-10T00:00:00Z" });
    expect(f.payments[2]!.rate).toBe(0.75);
    expect(f.recovered_by_retry).toBe(2);
    expect(f.payment_links).toHaveLength(3);
  });

  it("disputes.listDefenseReasons returns the reasons and their documents", async () => {
    const reasons = {
      object: "list",
      data: [
        { object: "defense_reason", code: "SupplyDefenseMaterial", satisfied: false, documents: [{ code: "GoodsOrServicesProvided", requirement: "required", available: true }, { code: "DefenseMaterial", requirement: "one_or_more" }] },
        { object: "defense_reason", code: "WithdrawalOfTheDispute", satisfied: true, documents: [] },
      ],
      has_more: false,
      next_cursor: null,
    };
    const { paymesh, calls } = client([{ status: 200, body: reasons }]);
    const page = await paymesh.disputes.listDefenseReasons("dsp_1");
    expect(calls[0]!.method).toBe("GET");
    expect(calls[0]!.url.pathname).toBe("/v1/disputes/dsp_1/defense_reasons");
    expect(page.data.map((r) => r.code)).toEqual(["SupplyDefenseMaterial", "WithdrawalOfTheDispute"]);
    expect(page.data[0]!.documents[0]!.requirement).toBe("required");
    expect(page.data[0]!.documents[0]!.available).toBe(true);
    expect(page.data[1]!.satisfied).toBe(true);
    expect(page.has_more).toBe(false);
  });

  it("disputes.retrieve exposes the defence-reason answer fields", async () => {
    const dispute = {
      id: "dsp_1",
      object: "dispute",
      status: "needs_response",
      evidence: { file_ids: ["file_1"], evidence: {}, defense_reason: "SupplyDefenseMaterial", document_types: { file_1: "DefenseMaterial" } },
      answer: { evidence: true, accept: true, file_types: [], one_file_per_type: false, file_required: true, max_text: 0, max_file_bytes: 2000000, defense_reasons: true, no_text: true, content_types: ["application/pdf", "image/jpeg", "image/tiff"] },
    };
    const { paymesh } = client([{ status: 200, body: dispute }]);
    const d = await paymesh.disputes.retrieve("dsp_1");
    expect(d.answer?.defense_reasons).toBe(true);
    expect(d.answer?.no_text).toBe(true);
    expect(d.answer?.content_types).toEqual(["application/pdf", "image/jpeg", "image/tiff"]);
    expect(d.evidence?.defense_reason).toBe("SupplyDefenseMaterial");
    expect(d.evidence?.document_types).toEqual({ file_1: "DefenseMaterial" });
  });

  it("admin.reconciliation.retrieveRun exposes a provider_report origin", async () => {
    const { paymesh } = client([{ status: 200, body: { id: "rr_1", object: "reconciliation_run", origin: "provider_report" } }]);
    const run = await paymesh.admin.reconciliation.retrieveRun("rr_1");
    const origin: import("../src/index.js").ReconciliationRunOrigin | undefined = run.origin;
    expect(origin).toBe("provider_report");
  });

  it("transfers.listEntries and listTotals filter, auto-page and decode", async () => {
    const entry = {"id":"xfe_1","object":"transfer_entry","type":"reversal","recipient_id":"trcp_1","transfer_id":"xfr_1","payment_id":"pay_1","order_id":"ORDER-1","reversal_id":"xfrv_1","refund_id":"rfd_1","amount":-15000,"currency":"INR","description":"Lamp","livemode":false,"created_at":"2026-12-14T00:01:00.000Z"};
    const total = {"id":"trcp_1:INR","object":"transfer_total","recipient_id":"trcp_1","recipient_name":"Seller A","recipient_reference":"seller-a","currency":"INR","transferred":60000,"transfer_count":2,"reversed":15000,"reversal_count":1,"net":45000,"livemode":false};
    const period = { from: "2026-12-01T00:00:00Z", to: "2027-01-01T00:00:00Z" };
    const done = { status: 200, body: { object: "list", data: [], has_more: false, next_cursor: null } };
    const { paymesh, calls } = client([
      { status: 200, body: { object: "list", data: [entry], has_more: true, next_cursor: "xfe_1" } },
      done,
      { status: 200, body: { object: "list", data: [total], has_more: true, next_cursor: "trcp_1:INR" } },
      done,
    ]);
    expect(await paymesh.transfers.listEntries({ ...period, recipient_id: "trcp_1" }).toArray()).toEqual([entry]);
    expect(await paymesh.transfers.listTotals({ ...period, group_by: "recipient" }).toArray()).toEqual([total]);
    expect(calls.map((c) => c.url.pathname)).toEqual(["/v1/transfer_entries", "/v1/transfer_entries", "/v1/transfer_totals", "/v1/transfer_totals"]);
    expect(Object.fromEntries(calls[1]!.url.searchParams)).toEqual({ ...period, recipient_id: "trcp_1", starting_after: "xfe_1" });
    expect(Object.fromEntries(calls[3]!.url.searchParams)).toEqual({ ...period, group_by: "recipient", starting_after: "trcp_1:INR" });
  });

  it("admin.adapters.list accepts a bare array or a list envelope", async () => {
    const a = { code: "razorpay" };
    const one = client([{ status: 200, body: [a] }]);
    expect(await one.paymesh.admin.adapters.list()).toEqual([a]);
    const two = client([{ status: 200, body: { object: "list", data: [a], has_more: false, next_cursor: null } }]);
    expect(await two.paymesh.admin.adapters.list()).toEqual([a]);
  });

  it("exposes webhooks on the instance and statically", () => {
    expect(typeof new PayMesh("sk_test_x").webhooks.constructEvent).toBe("function");
    expect(typeof PayMesh.webhooks.constructEvent).toBe("function");
  });
});

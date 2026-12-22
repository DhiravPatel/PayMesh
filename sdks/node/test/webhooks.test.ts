import { createHmac } from "node:crypto";
import { describe, expect, it } from "vitest";
import PayMesh, { SignatureVerificationError, Webhooks, parseSignatureHeader, webhooks } from "../src/index.js";
import type { Batch, Customer, Event, EventType, PaymentMethodToken, PaymentPageOrder, QRCode, RefundTransferReversal, Transfer, TransferPlan, VirtualAccount } from "../src/index.js";

const secret = "whsec_test_secret";
const now = 1764399600;
const event = {
  id: "evt_01",
  object: "event",
  type: "payment.succeeded",
  api_version: "2026-12-01",
  created_at: "2026-11-29T07:00:00.000Z",
  livemode: false,
  tenant_id: "ten_01",
  data: { object: { id: "pay_01", object: "payment", order_id: "order_12345", status: "succeeded" } },
  sequence: 4,
};
const body = JSON.stringify(event);
const sign = (payload: string, s: string, ts: number | string) =>
  createHmac("sha256", s).update(`${ts}.${payload}`).digest("hex");

function expectFailure(fn: () => unknown, code: string) {
  try {
    fn();
  } catch (e) {
    expect(e).toBeInstanceOf(SignatureVerificationError);
    expect((e as SignatureVerificationError).code).toBe(code);
    return;
  }
  throw new Error("expected SignatureVerificationError");
}

describe("webhooks.constructEvent", () => {
  const paymesh = new PayMesh("sk_test_x");

  it("returns a payment_method.detached event with the detached method", () => {
    const detached = JSON.stringify({ ...event, type: "payment_method.detached", data: { object: { id: "pmt_01", object: "payment_method", type: "card", customer_id: "cus_01", card: { brand: "visa", last4: "4242" }, connection_id: "conn_01", provider_token_kind: "provider_token", portable: false, status: "detached", livemode: false } }, sequence: 2 });
    const ev: Event<PaymentMethodToken> = paymesh.webhooks.constructEvent(detached, `v1=${sign(detached, secret, now)}`, String(now), secret, 300, now);
    expect(ev.type).toBe("payment_method.detached");
    expect(ev.data.object.status).toBe("detached");
    expect(ev.data.object.customer_id).toBe("cus_01");
  });

  it("returns a customer.updated event with the masked customer, the changed fields and where they changed", () => {
    const raw = JSON.stringify({ ...event, type: "customer.updated", data: { object: { id: "cus_01", object: "customer", email: "cu***@example.com", metadata: {}, anonymised: false, livemode: false }, changed_fields: ["email", "phone"], via: "customer_portal" } });
    const ev: Event<Customer> = paymesh.webhooks.constructEvent(raw, `v1=${sign(raw, secret, now)}`, String(now), secret, 300, now);
    const type: EventType = ev.type;
    expect(type).toBe("customer.updated");
    expect(ev.data.object.email).toBe("cu***@example.com");
    expect(ev.data.changed_fields).toEqual(["email", "phone"]);
    expect(ev.data.via).toBe("customer_portal");
  });

  it("returns payment_page_order.paid and batch.completed events with their objects", () => {
    const deliver = (type: string, object: unknown) => {
      const raw = JSON.stringify({ ...event, type, data: { object } });
      return paymesh.webhooks.constructEvent(raw, `v1=${sign(raw, secret, now)}`, String(now), secret, 300, now);
    };
    const paid: Event<PaymentPageOrder> = deliver("payment_page_order.paid", { id: "ppo_1", object: "payment_page_order", payment_page_id: "ppg_1", checkout_session_id: "cs_1", payment_id: "pay_1", status: "paid", amount: 90, currency: "INR", lines: [], discount: { coupon_id: "cpn_1", code: "FAIR10", amount: 10 } });
    expect(paid.data.object.payment_page_id).toBe("ppg_1");
    expect(paid.data.object.discount?.code).toBe("FAIR10");
    expect(paid.data.object.discount?.amount).toBe(10);
    const done: Event<Batch> = deliver("batch.completed", { id: "bat_1", object: "batch", type: "refunds", status: "completed", total: 2, created: 1, failed: 1 });
    expect(done.type).toBe("batch.completed");
    expect(done.data.object.failed).toBe(1);
  });

  it("returns qr_code.created and qr_code.closed events with the code", () => {
    const deliver = (type: EventType, object: unknown) => {
      const raw = JSON.stringify({ ...event, type, data: { object } });
      return paymesh.webhooks.constructEvent(raw, `v1=${sign(raw, secret, now)}`, String(now), secret, 300, now);
    };
    const created: Event<QRCode> = deliver("qr_code.created", { id: "qrc_1", object: "qr_code", status: "active", usage: "multiple_use", amount: null, currency: "INR", connection_id: "conn_1", expires_at: null, payments_count: 0, amount_received: 0, metadata: {}, livemode: false });
    expect(created.type).toBe("qr_code.created");
    expect(created.data.object.amount).toBeNull();
    const closed: Event<QRCode> = deliver("qr_code.closed", { id: "qrc_1", object: "qr_code", status: "closed", usage: "single_use", amount: 25000, close_reason: "paid", payments_count: 1, amount_received: 25000 });
    expect(closed.type).toBe("qr_code.closed");
    expect(closed.data.object.close_reason).toBe("paid");
  });

  it("returns virtual_account.created and virtual_account.closed events with the account", () => {
    const deliver = (type: EventType, object: unknown) => {
      const raw = JSON.stringify({ ...event, type, data: { object } });
      return paymesh.webhooks.constructEvent(raw, `v1=${sign(raw, secret, now)}`, String(now), secret, 300, now);
    };
    const created: Event<VirtualAccount> = deliver("virtual_account.created", { id: "vacc_1", object: "virtual_account", status: "active", receivers: ["bank_account"], bank_account: { account_number: "1112220061746877", ifsc: "RATN0VAAPIS" }, currency: "INR", connection_id: "conn_1", expires_at: null, payments_count: 0, amount_received: 0, metadata: {}, livemode: false });
    expect(created.type).toBe("virtual_account.created");
    expect(created.data.object.bank_account?.account_number).toBe("1112220061746877");
    const closed: Event<VirtualAccount> = deliver("virtual_account.closed", { id: "vacc_1", object: "virtual_account", status: "closed", receivers: ["vpa"], vpa: "pm.va@sandbox", close_reason: "expired", payments_count: 1, amount_received: 2500000 });
    expect(closed.type).toBe("virtual_account.closed");
    expect(closed.data.object.close_reason).toBe("expired");
  });

  it("returns transfer.processed, transfer.failed and transfer.reversed events with the transfer", () => {
    const deliver = (type: EventType, object: unknown) => {
      const raw = JSON.stringify({ ...event, type, data: { object } });
      return paymesh.webhooks.constructEvent(raw, `v1=${sign(raw, secret, now)}`, String(now), secret, 300, now);
    };
    const base = { id: "xfr_1", object: "transfer", payment_id: "pay_1", recipient_id: "trcp_1", amount: 60000, currency: "INR", amount_reversed: 0, on_hold: false, hold_until: null, metadata: {}, livemode: false, created_at: "2026-12-14T00:00:00.000Z" };
    const processed: Event<Transfer> = deliver("transfer.processed", { ...base, status: "processed", settlement_status: "pending", processed_at: "2026-12-14T00:01:00.000Z" });
    expect(processed.type).toBe("transfer.processed");
    expect(processed.data.object.processed_at).toBe("2026-12-14T00:01:00.000Z");
    const failed: Event<Transfer> = deliver("transfer.failed", { ...base, status: "failed", failure_code: "provider_unconfirmed", failure_message: "never confirmed" });
    expect(failed.type).toBe("transfer.failed");
    expect(failed.data.object.failure_code).toBe("provider_unconfirmed");
    const reversed: Event<Transfer> = deliver("transfer.reversed", { ...base, status: "partially_reversed", amount_reversed: 20000 });
    expect(reversed.type).toBe("transfer.reversed");
    expect(reversed.data.object.amount_reversed).toBe(20000);
  });

  it("returns transfer_plan.failed events with the plan", () => {
    const raw = JSON.stringify({ ...event, type: "transfer_plan.failed", data: { object: { object: "transfer_plan", payment_id: "pay_1", status: "failed", transfers: [{ recipient_id: "trcp_1", percent: 87.5 }, { recipient_id: "trcp_2", amount: 2000, on_hold: true, hold_days: 7 }], transfer_ids: [], failure_message: "The recipient trcp_2 is disabled", livemode: false, created_at: "2026-12-14T00:00:00.000Z", updated_at: "2026-12-14T00:01:00.000Z" } } });
    const ev: Event<TransferPlan> = paymesh.webhooks.constructEvent(raw, `v1=${sign(raw, secret, now)}`, String(now), secret, 300, now);
    const type: EventType = ev.type;
    expect(type).toBe("transfer_plan.failed");
    expect([ev.data.object.object, ev.data.object.payment_id, ev.data.object.status, ev.data.object.failure_message]).toEqual(["transfer_plan", "pay_1", "failed", "The recipient trcp_2 is disabled"]);
    expect(ev.data.object.transfers[0]!.percent).toBe(87.5);
    expect(ev.data.object.transfers[1]!.hold_days).toBe(7);
  });

  it("returns refund_transfer_reversal.failed events with the refund's reversal", () => {
    const raw = JSON.stringify({ ...event, type: "refund_transfer_reversal.failed", data: { object: { object: "refund_transfer_reversal", refund_id: "rfd_1", payment_id: "pay_1", status: "failed", reversal_ids: ["xfrv_1"], failure_message: "Insufficient balance at the recipient", livemode: false, created_at: "2026-12-14T00:00:00.000Z", updated_at: "2026-12-14T00:01:00.000Z" } } });
    const ev: Event<RefundTransferReversal> = paymesh.webhooks.constructEvent(raw, `v1=${sign(raw, secret, now)}`, String(now), secret, 300, now);
    const type: EventType = ev.type;
    expect(type).toBe("refund_transfer_reversal.failed");
    expect([ev.data.object.object, ev.data.object.refund_id, ev.data.object.payment_id, ev.data.object.status, ev.data.object.reversal_ids, ev.data.object.failure_message]).toEqual(["refund_transfer_reversal", "rfd_1", "pay_1", "failed", ["xfrv_1"], "Insufficient balance at the recipient"]);
  });

  it("verifies a valid signature (string body) and returns the parsed event", () => {
    const ev = paymesh.webhooks.constructEvent(body, `v1=${sign(body, secret, now)}`, String(now), secret, 300, now);
    expect(ev.id).toBe("evt_01");
    expect(ev.type).toBe("payment.succeeded");
    expect(ev.data.object.order_id).toBe("order_12345");
  });

  it("accepts a Buffer / Uint8Array body", () => {
    const ev = webhooks.constructEvent(Buffer.from(body), `v1=${sign(body, secret, now)}`, String(now), secret, 300, now);
    expect(ev.id).toBe("evt_01");
    const u8 = new TextEncoder().encode(body);
    expect(webhooks.constructEvent(u8, `v1=${sign(body, secret, now)}`, String(now), secret, 300, now).id).toBe("evt_01");
  });

  it("uses the system clock by default", () => {
    const ts = Math.floor(Date.now() / 1000);
    const ev = PayMesh.webhooks.constructEvent(body, `v1=${sign(body, secret, ts)}`, String(ts), secret);
    expect(ev.id).toBe("evt_01");
  });

  it("rejects a tampered body", () => {
    const sig = `v1=${sign(body, secret, now)}`;
    expectFailure(() => webhooks.constructEvent(body.replace("250000", "1").replace("order_12345", "order_99999"), sig, String(now), secret, 300, now), "signature_mismatch");
  });

  it("rejects a tampered timestamp", () => {
    const sig = `v1=${sign(body, secret, now)}`;
    expectFailure(() => webhooks.constructEvent(body, sig, String(now + 1), secret, 300, now), "signature_mismatch");
  });

  it("rejects the wrong secret", () => {
    expectFailure(() => webhooks.constructEvent(body, `v1=${sign(body, "whsec_other", now)}`, String(now), secret, 300, now), "signature_mismatch");
  });

  it("rejects an expired timestamp (> tolerance in the past)", () => {
    const ts = now - 301;
    expectFailure(() => webhooks.constructEvent(body, `v1=${sign(body, secret, ts)}`, String(ts), secret, 300, now), "timestamp_outside_tolerance");
  });

  it("rejects a timestamp too far in the future", () => {
    const ts = now + 301;
    expectFailure(() => webhooks.constructEvent(body, `v1=${sign(body, secret, ts)}`, String(ts), secret, 300, now), "timestamp_outside_tolerance");
  });

  it("accepts exactly at the tolerance boundary and honours a custom tolerance", () => {
    const ts = now - 300;
    expect(webhooks.constructEvent(body, `v1=${sign(body, secret, ts)}`, String(ts), secret, 300, now).id).toBe("evt_01");
    const old = now - 1000;
    expect(webhooks.constructEvent(body, `v1=${sign(body, secret, old)}`, String(old), secret, 1200, now).id).toBe("evt_01");
  });

  it("accepts any of multiple v1 signatures during secret rotation", () => {
    const header = `v1=${sign(body, "whsec_new", now)}, v1=${sign(body, secret, now)}`;
    expect(webhooks.constructEvent(body, header, String(now), secret, 300, now).id).toBe("evt_01");
    expect(webhooks.constructEvent(body, header, String(now), "whsec_new", 300, now).id).toBe("evt_01");
    expectFailure(() => webhooks.constructEvent(body, header, String(now), "whsec_third", 300, now), "signature_mismatch");
  });

  it("tolerates odd spacing and ignores unknown schemes", () => {
    const header = ` v0=deadbeef ,v1=${sign(body, secret, now)},  v2=abc `;
    expect(webhooks.constructEvent(body, header, String(now), secret, 300, now).id).toBe("evt_01");
  });

  it("rejects a header without v1 values", () => {
    expectFailure(() => webhooks.constructEvent(body, "v0=abc", String(now), secret, 300, now), "no_signatures");
    expectFailure(() => webhooks.constructEvent(body, "", String(now), secret, 300, now), "no_signatures");
    expectFailure(() => webhooks.constructEvent(body, undefined, String(now), secret, 300, now), "no_signatures");
  });

  it("rejects a missing or non-numeric timestamp", () => {
    const sig = `v1=${sign(body, secret, now)}`;
    expectFailure(() => webhooks.constructEvent(body, sig, "abc", secret, 300, now), "invalid_timestamp");
    expectFailure(() => webhooks.constructEvent(body, sig, undefined, secret, 300, now), "invalid_timestamp");
  });

  it("rejects an empty secret and parsed-JSON bodies", () => {
    expectFailure(() => webhooks.constructEvent(body, `v1=${sign(body, secret, now)}`, String(now), "", 300, now), "missing_secret");
    expectFailure(
      () => webhooks.constructEvent(event as unknown as string, `v1=${sign(body, secret, now)}`, String(now), secret, 300, now),
      "invalid_payload",
    );
  });

  it("rejects a correctly signed but non-JSON payload", () => {
    const raw = "not json";
    expectFailure(() => webhooks.constructEvent(raw, `v1=${sign(raw, secret, now)}`, String(now), secret, 300, now), "invalid_payload");
  });

  it("generateSignature and generateTestHeaders round-trip", () => {
    const w = new Webhooks();
    expect(w.generateSignature(body, secret, now)).toBe(sign(body, secret, now));
    const headers = w.generateTestHeaders({ payload: body, secret: ["whsec_new", secret], timestamp: now });
    expect(headers["PayMesh-Timestamp"]).toBe(String(now));
    expect(parseSignatureHeader(headers["PayMesh-Signature"])).toHaveLength(2);
    expect(w.constructEvent(body, headers["PayMesh-Signature"], headers["PayMesh-Timestamp"], secret, 300, now).id).toBe("evt_01");
  });
});

describe("webhooks.constructCustomerMessage", () => {
  const message = JSON.stringify({ id: "msg_01", object: "customer_message", kind: "payment_link", channel: "sms", to: "+919800000000", text: "Pay 250.00 to Acme: https://pay.example/l/1", template: "payment_link", variables: { merchant: "Acme", amount: "250.00", url: "https://pay.example/l/1" }, object_type: "payment_link", object_id: "plink_01", livemode: false, created_at: "2026-12-01T07:00:00Z" });

  it("verifies a correctly signed message and returns the payload", () => {
    const m = new PayMesh("sk_test_x").webhooks.constructCustomerMessage(message, `v1=${sign(message, secret, now)}`, String(now), secret, 300, now);
    expect(m.id).toBe("msg_01");
    expect(m.channel).toBe("sms");
    expect(m.to).toBe("+919800000000");
    expect(m.variables["amount"]).toBe("250.00");
  });

  it("rejects a wrong signature", () => {
    expectFailure(() => webhooks.constructCustomerMessage(message, `v1=${sign(message, "whsec_other", now)}`, String(now), secret, 300, now), "signature_mismatch");
    expectFailure(() => webhooks.constructCustomerMessage(message + " ", `v1=${sign(message, secret, now)}`, String(now), secret, 300, now), "signature_mismatch");
  });
});

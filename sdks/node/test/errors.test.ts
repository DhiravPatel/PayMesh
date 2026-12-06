import { describe, expect, it } from "vitest";
import {
  APIError,
  AuthenticationError,
  IdempotencyError,
  InvalidRequestError,
  PayMeshError,
  PaymentError,
  PermissionError,
  RateLimitError,
} from "../src/index.js";
import { apiError, client } from "./helpers.js";

describe("error mapping", () => {
  const cases: [number, string, string, new (...a: never[]) => PayMeshError][] = [
    [400, "invalid_request_error", "amount_invalid", InvalidRequestError],
    [400, "invalid_request_error", "unknown_field", InvalidRequestError],
    [400, "invalid_request_error", "idempotency_key_required", IdempotencyError],
    [401, "authentication_error", "authentication_failed", AuthenticationError],
    [401, "authentication_error", "mfa_required", AuthenticationError],
    [402, "payment_error", "risk_blocked", PaymentError],
    [403, "permission_error", "permission_denied", PermissionError],
    [403, "permission_error", "reauthentication_required", PermissionError],
    [404, "invalid_request_error", "resource_missing", InvalidRequestError],
    [409, "invalid_request_error", "state_transition_invalid", InvalidRequestError],
    [409, "invalid_request_error", "idempotency_request_in_progress", IdempotencyError],
    [413, "invalid_request_error", "payload_too_large", InvalidRequestError],
    [422, "invalid_request_error", "idempotency_key_reused", IdempotencyError],
    [422, "invalid_request_error", "refund_amount_exceeds_refundable", InvalidRequestError],
    [429, "rate_limit_error", "rate_limited", RateLimitError],
    [500, "api_error", "internal_error", APIError],
    [502, "provider_error", "provider_unavailable", APIError],
    [503, "api_error", "service_unavailable", APIError],
  ];

  it.each(cases)("%i %s/%s", async (status, type, code, Cls) => {
    const { paymesh } = client([apiError(status, type, code, { param: "amount", doc_url: `https://docs/errors#${code}` })], { maxRetries: 0 });
    const err = await paymesh.payments.create({ amount: 1, currency: "INR", order_id: "o" }).catch((e) => e);
    expect(err).toBeInstanceOf(Cls);
    expect(err).toBeInstanceOf(PayMeshError);
    expect(err.name).toBe(Cls.name);
    expect(err.statusCode).toBe(status);
    expect(err.type).toBe(type);
    expect(err.code).toBe(code);
    expect(err.param).toBe("amount");
    expect(err.requestId).toBe("req_body");
    expect(err.docUrl).toBe(`https://docs/errors#${code}`);
    expect(err.message).toBe(`${code} happened`);
    expect(err.raw).toEqual({ error: expect.objectContaining({ code }) });
    expect(typeof err.rawBody).toBe("string");
  });

  it("uses the body's retryable flag and derives it when absent", async () => {
    const a = client([apiError(500, "api_error", "internal_error", { retryable: false })], { maxRetries: 0 });
    expect((await a.paymesh.payments.retrieve("p").catch((e) => e)).retryable).toBe(false);
    const b = client([{ status: 503, body: { error: { type: "api_error", code: "service_unavailable" } } }], { maxRetries: 0 });
    expect((await b.paymesh.payments.retrieve("p").catch((e) => e)).retryable).toBe(true);
    const c = client([{ status: 400, body: { error: { type: "invalid_request_error", code: "invalid_request" } } }]);
    expect((await c.paymesh.payments.retrieve("p").catch((e) => e)).retryable).toBe(false);
  });

  it("falls back to the PayMesh-Request-Id header", async () => {
    const { paymesh } = client([{ status: 404, body: { error: { type: "invalid_request_error", code: "resource_missing" } }, headers: { "PayMesh-Request-Id": "req_hdr" } }]);
    const err = await paymesh.payments.retrieve("pay_x").catch((e) => e);
    expect(err.requestId).toBe("req_hdr");
    expect(err.headers.get("paymesh-request-id")).toBe("req_hdr");
  });

  it("handles non-JSON error bodies", async () => {
    const { paymesh } = client([{ status: 502, body: "<html>Bad gateway</html>" }], { maxRetries: 0 });
    const err = await paymesh.payments.retrieve("pay_x").catch((e) => e);
    expect(err).toBeInstanceOf(APIError);
    expect(err.rawBody).toBe("<html>Bad gateway</html>");
    expect(err.code).toBeUndefined();
    expect(err.message).toContain("502");
  });

  it("exposes provider details and Retry-After on RateLimitError", async () => {
    const { paymesh } = client(
      [{ status: 429, body: { error: { type: "rate_limit_error", code: "rate_limited", provider: { code: "x", connection_id: "conn_1" } } }, headers: { "Retry-After": "7" } }],
      { maxRetries: 0 },
    );
    const err = await paymesh.payments.retrieve("p").catch((e) => e);
    expect(err).toBeInstanceOf(RateLimitError);
    expect(err.retryAfter).toBe(7);
    expect(err.provider.connection_id).toBe("conn_1");
  });
});

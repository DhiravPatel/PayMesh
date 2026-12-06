import http from "node:http";
import type { AddressInfo } from "node:net";
import { afterEach, describe, expect, it } from "vitest";
import PayMesh, {
  APIError,
  ConnectionError,
  IdempotencyError,
  InvalidRequestError,
  RateLimitError,
  parseRetryAfter,
} from "../src/index.js";
import { UUID_V4, apiError, client, payment } from "./helpers.js";

const ok = { status: 201, body: payment };

describe("retry policy", () => {
  it("reuses the generated idempotency key across retries", async () => {
    const { paymesh, calls } = client([apiError(503, "api_error", "service_unavailable"), { error: new TypeError("fetch failed") }, ok]);
    const p = await paymesh.payments.create({ amount: 1, currency: "INR", order_id: "o" });
    expect(calls).toHaveLength(3);
    const keys = new Set(calls.map((c) => c.headers["idempotency-key"]));
    expect(keys.size).toBe(1);
    expect([...keys][0]).toMatch(UUID_V4);
    expect(p.lastResponse.attempts).toBe(3);
    // Body is byte-identical on every attempt.
    expect(new Set(calls.map((c) => c.body)).size).toBe(1);
  });

  it("reuses a caller-supplied key across retries", async () => {
    const { paymesh, calls } = client([apiError(500, "api_error", "internal_error"), ok]);
    await paymesh.refunds.create({ payment_id: "pay_1" }, { idempotencyKey: "rfd-key-1" });
    expect(calls.map((c) => c.headers["idempotency-key"])).toEqual(["rfd-key-1", "rfd-key-1"]);
  });

  const retried: [string, ReturnType<typeof apiError> | { error: Error }][] = [
    ["connection error", { error: new TypeError("fetch failed") }],
    ["409 idempotency_request_in_progress", apiError(409, "invalid_request_error", "idempotency_request_in_progress")],
    ["429 rate_limited", apiError(429, "rate_limit_error", "rate_limited")],
    ["500 internal_error", apiError(500, "api_error", "internal_error")],
    ["502 provider_error", apiError(502, "provider_error", "provider_unavailable")],
    ["503 service_unavailable", apiError(503, "api_error", "service_unavailable")],
    ["504 provider_timeout", apiError(504, "provider_error", "provider_timeout")],
  ];
  it.each(retried)("retries on %s (max 2 retries = 3 attempts)", async (_n, reply) => {
    const { paymesh, calls, sleeps } = client([reply]);
    await expect(paymesh.payments.create({ amount: 1, currency: "INR", order_id: "o" })).rejects.toBeDefined();
    expect(calls).toHaveLength(3);
    expect(sleeps).toHaveLength(2);
  });

  it.each(retried)("recovers after %s", async (_n, reply) => {
    const { paymesh, calls } = client([reply, ok]);
    const p = await paymesh.payments.create({ amount: 1, currency: "INR", order_id: "o" });
    expect(p.id).toBe("pay_01");
    expect(calls).toHaveLength(2);
  });

  const notRetried: [string, ReturnType<typeof apiError>][] = [
    ["400 invalid_request", apiError(400, "invalid_request_error", "invalid_request", { param: "amount" })],
    ["400 idempotency_key_required", apiError(400, "invalid_request_error", "idempotency_key_required")],
    ["401 authentication_failed", apiError(401, "authentication_error", "authentication_failed")],
    ["402 risk_blocked", apiError(402, "payment_error", "risk_blocked")],
    ["403 permission_denied", apiError(403, "permission_error", "permission_denied")],
    ["404 resource_missing", apiError(404, "invalid_request_error", "resource_missing")],
    ["409 state_transition_invalid", apiError(409, "invalid_request_error", "state_transition_invalid")],
    ["409 order_id_duplicate", apiError(409, "invalid_request_error", "order_id_duplicate")],
    ["422 idempotency_key_reused", apiError(422, "invalid_request_error", "idempotency_key_reused")],
    ["422 routing_no_eligible_provider", apiError(422, "invalid_request_error", "routing_no_eligible_provider")],
  ];
  it.each(notRetried)("does not retry %s", async (_n, reply) => {
    const { paymesh, calls, sleeps } = client([reply, ok]);
    await expect(paymesh.payments.create({ amount: 1, currency: "INR", order_id: "o" })).rejects.toBeDefined();
    expect(calls).toHaveLength(1);
    expect(sleeps).toHaveLength(0);
  });

  it("retries GETs too, without an idempotency key", async () => {
    const { paymesh, calls } = client([apiError(503, "api_error", "service_unavailable"), { status: 200, body: payment }]);
    await paymesh.payments.retrieve("pay_01");
    expect(calls).toHaveLength(2);
    expect(calls.every((c) => c.headers["idempotency-key"] === undefined)).toBe(true);
  });

  it("honours Retry-After (seconds)", async () => {
    const { paymesh, sleeps } = client([
      { status: 429, body: { error: { type: "rate_limit_error", code: "rate_limited" } }, headers: { "Retry-After": "3" } },
      { status: 409, body: { error: { type: "invalid_request_error", code: "idempotency_request_in_progress" } }, headers: { "Retry-After": "1" } },
      ok,
    ]);
    await paymesh.payments.create({ amount: 1, currency: "INR", order_id: "o" });
    expect(sleeps).toEqual([3000, 1000]);
  });

  it("ignores absurd Retry-After values and falls back to jittered backoff", async () => {
    const { paymesh, sleeps } = client([{ status: 503, body: {}, headers: { "Retry-After": "3600" } }, ok], {
      retryBaseDelay: 100,
      retryMaxDelay: 1000,
    });
    await paymesh.payments.create({ amount: 1, currency: "INR", order_id: "o" });
    expect(sleeps[0]).toBeGreaterThanOrEqual(0);
    expect(sleeps[0]).toBeLessThan(100);
  });

  it("uses exponential backoff with full jitter capped at retryMaxDelay", () => {
    const p = new PayMesh("sk_test_x", { retryBaseDelay: 500, retryMaxDelay: 8000 });
    for (let i = 0; i < 200; i++) {
      expect(p.retryDelay(0)).toBeLessThan(500);
      expect(p.retryDelay(1)).toBeLessThan(1000);
      expect(p.retryDelay(10)).toBeLessThan(8000);
      expect(p.retryDelay(1)).toBeGreaterThanOrEqual(0);
    }
  });

  it("parses Retry-After HTTP-dates", () => {
    const now = Date.parse("2026-12-04T00:00:00Z");
    expect(parseRetryAfter("Fri, 04 Dec 2026 00:00:05 GMT", now)).toBe(5000);
    expect(parseRetryAfter("2", now)).toBe(2000);
    expect(parseRetryAfter("garbage", now)).toBeUndefined();
    expect(parseRetryAfter(null, now)).toBeUndefined();
  });

  it("respects maxRetries from client and request options", async () => {
    const a = client([apiError(503, "api_error", "service_unavailable")], { maxRetries: 0 });
    await expect(a.paymesh.payments.retrieve("pay_01")).rejects.toBeInstanceOf(APIError);
    expect(a.calls).toHaveLength(1);
    const b = client([apiError(503, "api_error", "service_unavailable")]);
    await expect(b.paymesh.payments.retrieve("pay_01", undefined, { maxRetries: 1 })).rejects.toBeInstanceOf(APIError);
    expect(b.calls).toHaveLength(2);
  });

  it("raises ConnectionError after exhausting retries on network failures", async () => {
    const { paymesh, calls } = client([{ error: new TypeError("fetch failed") }]);
    const err = await paymesh.payments.create({ amount: 1, currency: "INR", order_id: "o" }).catch((e) => e);
    expect(err).toBeInstanceOf(ConnectionError);
    expect(err.retryable).toBe(true);
    expect(err.code).toBe("connection_error");
    expect(calls).toHaveLength(3);
  });

  it("returns the final typed error after exhausting retries", async () => {
    const { paymesh } = client([apiError(409, "invalid_request_error", "idempotency_request_in_progress")]);
    const err = await paymesh.payments.create({ amount: 1, currency: "INR", order_id: "o" }).catch((e) => e);
    expect(err).toBeInstanceOf(IdempotencyError);
    expect(err).not.toBeInstanceOf(RateLimitError);
  });

  it("stops when the caller aborts", async () => {
    const ac = new AbortController();
    ac.abort();
    const { paymesh, calls } = client([ok]);
    const err = await paymesh.payments.create({ amount: 1, currency: "INR", order_id: "o" }, { signal: ac.signal }).catch((e) => e);
    expect(err).toBeInstanceOf(ConnectionError);
    expect(err.code).toBe("aborted");
    expect(calls).toHaveLength(0);
  });

  it("rejects InvalidRequestError for 400 without retrying", async () => {
    const { paymesh } = client([apiError(400, "invalid_request_error", "amount_invalid", { param: "amount" })]);
    await expect(paymesh.payments.create({ amount: -1, currency: "INR", order_id: "o" })).rejects.toBeInstanceOf(InvalidRequestError);
  });
});

describe("against a real HTTP server", () => {
  let server: http.Server | undefined;
  afterEach(
    () =>
      new Promise<void>((r) => {
        if (!server) return r();
        server.closeAllConnections();
        server.close(() => r());
      }),
  );

  function start(handler: http.RequestListener): Promise<string> {
    server = http.createServer(handler);
    return new Promise((resolve) => server!.listen(0, "127.0.0.1", () => resolve(`http://127.0.0.1:${(server!.address() as AddressInfo).port}`)));
  }

  it("times out slow responses and retries with the same key", async () => {
    const seen: string[] = [];
    const baseUrl = await start((req, res) => {
      seen.push(String(req.headers["idempotency-key"]));
      if (seen.length === 1) {
        setTimeout(() => res.end(), 500); // never answers within the timeout
        return;
      }
      res.writeHead(201, { "content-type": "application/json" });
      res.end(JSON.stringify(payment));
    });
    const paymesh = new PayMesh("sk_test_x", { baseUrl, writeTimeout: 100, sleep: async () => {} });
    const p = await paymesh.payments.create({ amount: 1, currency: "INR", order_id: "o" });
    expect(p.id).toBe("pay_01");
    expect(seen).toHaveLength(2);
    expect(seen[0]).toBe(seen[1]);
    expect(seen[0]).toMatch(UUID_V4);
  });

  it("reports timeouts as ConnectionError with timedOut=true", async () => {
    const baseUrl = await start((_req, res) => {
      setTimeout(() => res.end(), 300);
    });
    const paymesh = new PayMesh("sk_test_x", { baseUrl, maxRetries: 0 });
    const err = await paymesh.payments.retrieve("pay_01", undefined, { timeout: 50 }).catch((e) => e);
    expect(err).toBeInstanceOf(ConnectionError);
    expect(err.timedOut).toBe(true);
    expect(err.code).toBe("timeout");
  });

  it("retries connection refused", async () => {
    const baseUrl = await start((_req, res) => res.end());
    await new Promise<void>((r) => server!.close(() => r()));
    server = undefined;
    const sleeps: number[] = [];
    const paymesh = new PayMesh("sk_test_x", { baseUrl, sleep: async (ms) => void sleeps.push(ms) });
    await expect(paymesh.payments.retrieve("pay_01")).rejects.toBeInstanceOf(ConnectionError);
    expect(sleeps).toHaveLength(2);
  });
});

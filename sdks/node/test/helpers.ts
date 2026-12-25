import PayMesh, { type PayMeshOptions } from "../src/index.js";

export interface RecordedCall {
  url: URL;
  method: string;
  headers: Record<string, string>;
  body: string | undefined;
}

export type MockReply =
  | { status: number; body?: unknown; headers?: Record<string, string> }
  | { error: Error }
  | ((call: RecordedCall) => Response | Promise<Response>);

/** A fetch mock that serves queued replies (the last one repeats) and records every call. */
export function mockFetch(replies: MockReply[]) {
  const calls: RecordedCall[] = [];
  let i = 0;
  const fn = async (input: string | URL | Request, init?: RequestInit): Promise<Response> => {
    const headers: Record<string, string> = {};
    new Headers(init?.headers).forEach((v, k) => (headers[k] = v));
    const call: RecordedCall = {
      url: new URL(String(input)),
      method: init?.method ?? "GET",
      headers,
      body: typeof init?.body === "string" ? init.body : undefined,
    };
    calls.push(call);
    const reply = replies[Math.min(i++, replies.length - 1)]!;
    if (typeof reply === "function") return reply(call);
    if ("error" in reply) throw reply.error;
    const text = reply.body === undefined ? "" : typeof reply.body === "string" ? reply.body : JSON.stringify(reply.body);
    return new Response(reply.status === 204 ? null : text, {
      status: reply.status,
      headers: { "content-type": "application/json", ...(reply.headers ?? {}) },
    });
  };
  return { fetch: fn as unknown as typeof fetch, calls };
}

export function client(replies: MockReply[], options: PayMeshOptions = {}) {
  const m = mockFetch(replies);
  const sleeps: number[] = [];
  const paymesh = new PayMesh("sk_test_123", {
    baseUrl: "http://paymesh.test",
    allowInsecureHttp: true,
    fetch: m.fetch,
    sleep: async (ms) => {
      sleeps.push(ms);
    },
    ...options,
  });
  return { paymesh, calls: m.calls, sleeps };
}

export const payment = {
  id: "pay_01",
  object: "payment",
  order_id: "order_12345",
  amount: 250000,
  currency: "INR",
  status: "requires_customer_action",
  outcome_uncertain: false,
  capture_method: "automatic",
  next_action: { type: "upi_intent", upi_intent: { intent_url: "upi://pay?pa=x" } },
  checkout_url: "https://checkout.paymesh.example/cs_01",
  amount_capturable: 0,
  amount_captured: 0,
  amount_refunded: 0,
  amount_refund_pending: 0,
  refund_status: "none",
  late_success: false,
  created_at: "2026-11-29T07:00:00.000Z",
  updated_at: "2026-11-29T07:00:00.000Z",
  livemode: false,
  metadata: {},
};

export function apiError(status: number, type: string, code: string, extra: Record<string, unknown> = {}) {
  return { status, body: { error: { type, code, message: `${code} happened`, request_id: "req_body", ...extra } } };
}

export const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

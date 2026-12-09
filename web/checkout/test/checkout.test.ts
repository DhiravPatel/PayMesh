import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { mountCheckout, orderMethods, buildPaymentMethod } from "../src/checkout";
import { readFileSync } from "node:fs";
import { nav } from "../src/nav";
import { currencyDecimals, formatAmount, sessionIdFromSecret } from "../src/util";
import type { PublicSession } from "../src/types";

const SECRET = "cs_01JDA6S4W5Y7Q8Z9X0V1B2N3M4_secret_abcDEF123";
const SID = "cs_01JDA6S4W5Y7Q8Z9X0V1B2N3M4";
const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

interface Call {
  method: string;
  url: string;
  headers: Record<string, string>;
  body: unknown;
}
type Reply = { status: number; body?: unknown } | Error;

function session(over: Partial<PublicSession> = {}): PublicSession {
  return {
    id: SID,
    object: "checkout_session_public",
    status: "open",
    amount: 250000,
    currency: "INR",
    method_order: [],
    eligible_methods: [
      { type: "wallet", flows: [] },
      { type: "netbanking", flows: ["redirect"], banks: [
        { code: "HDFC", name: "HDFC Bank", available: true },
        { code: "SBIN", name: "State Bank of India", available: false },
      ] },
      { type: "card", flows: ["provider_hosted"] },
      { type: "upi", flows: ["intent", "qr"] },
    ],
    payment: null,
    ...over,
  };
}

function payment(status: string, extra: Record<string, unknown> = {}) {
  return { id: "pay_01", status, outcome_uncertain: false, ...extra };
}

/** Scripted fetch: replies are consumed per "METHOD /suffix" key; the last one repeats. */
function scriptedFetch(script: Record<string, Reply[]>) {
  const calls: Call[] = [];
  const fn = vi.fn(async (url: string, init: RequestInit) => {
    const method = init.method || "GET";
    const suffix = url.slice(url.indexOf(SID) + SID.length);
    const key = `${method} ${suffix}`;
    calls.push({ method, url, headers: init.headers as Record<string, string>, body: init.body ? JSON.parse(String(init.body)) : undefined });
    const queue = script[key];
    if (!queue || !queue.length) throw new Error("unexpected " + key);
    const reply = queue.length > 1 ? queue.shift()! : queue[0];
    if (reply instanceof Error) throw reply;
    return new Response(reply.body === undefined ? null : JSON.stringify(reply.body), {
      status: reply.status,
      headers: { "Content-Type": "application/json", "PayMesh-Request-Id": "req_test" },
    });
  });
  return { fn: fn as unknown as typeof fetch, calls };
}

async function flush() {
  for (let i = 0; i < 5; i++) await vi.advanceTimersByTimeAsync(0);
}

function container() {
  document.body.textContent = "";
  const c = document.createElement("div");
  c.id = "pm";
  document.body.appendChild(c);
  return c;
}

function liveRegion(c: HTMLElement) {
  return c.querySelector("[aria-live=polite]")!;
}

function submitMethods(c: HTMLElement) {
  c.querySelector("form.pm-methods")!.dispatchEvent(new Event("submit", { cancelable: true }));
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-04T10:00:00.000Z"));
});
afterEach(() => {
  vi.useRealTimers();
});

describe("helpers", () => {
  it("derives the session id from the client secret", () => {
    expect(sessionIdFromSecret(SECRET)).toBe(SID);
    expect(sessionIdFromSecret("cs_abc_secret_")).toBeNull();
    expect(sessionIdFromSecret("pk_test_x")).toBeNull();
  });

  it("orders methods by method_order, then the INR default order", () => {
    const m = session().eligible_methods!;
    expect(orderMethods(m).map((x) => x.type)).toEqual(["upi", "card", "netbanking", "wallet"]);
    expect(orderMethods(m, ["wallet", "card"]).map((x) => x.type)).toEqual(["wallet", "card", "upi", "netbanking"]);
  });

  it("builds payment_method objects per spec 04 §4.3.2", () => {
    expect(buildPaymentMethod("upi", { flow: "qr" })).toEqual({ type: "upi", upi: { flow: "qr" } });
    expect(buildPaymentMethod("upi", { flow: "collect", vpa: "a@b" })).toEqual({ type: "upi", upi: { flow: "collect", vpa: "a@b" } });
    expect(buildPaymentMethod("netbanking", { bank: "HDFC" })).toEqual({ type: "netbanking", netbanking: { bank_code: "HDFC" } });
    expect(buildPaymentMethod("card", {})).toEqual({ type: "card", card: { provider_hosted: true } });
  });
});

describe("amounts", () => {
  it("has the decimals of the server's currency table, whatever the browser thinks", () => {
    const go = readFileSync("../../adapters/sdk/money.go", "utf8");
    const table = Array.from(go.matchAll(/"([A-Z]{3})": (\d)/g), (m) => [m[1], Number(m[2])] as const);
    expect(table.length).toBeGreaterThan(140);
    for (const [cur, digits] of table) expect([cur, currencyDecimals(cur)]).toEqual([cur, digits]);
    expect(formatAmount(150000, "RSD", "en-IN")).toMatch(/1,500\.00/);
    expect(formatAmount(1500, "JPY", "en-IN")).toMatch(/1,500$/);
  });
});

describe("ways on for the customer", () => {
  const button = (c: HTMLElement, text: string) => Array.from(c.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === text);
  const redirect = session({ payment: payment("requires_customer_action", { next_action: { type: "redirect", redirect: { url: "https://bank.example/1", method: "GET" } } }) });
  const start = (script: Record<string, Reply[]>, onError?: () => void) => {
    const c = container();
    const f = scriptedFetch(script);
    mountCheckout({ clientSecret: SECRET, container: c, baseUrl: "https://pm.example", fetch: f.fn, onError });
    return { c, calls: f.calls };
  };
  beforeEach(() => sessionStorage.clear());
  afterEach(() => vi.restoreAllMocks());

  it("opens the provider's form again after the customer closed it", async () => {
    const opened: Array<{ modal: { ondismiss(): void } }> = [];
    (window as unknown as Record<string, unknown>).Razorpay = function (o: (typeof opened)[0]) {
      opened.push(o);
      return { open: () => undefined };
    };
    const { c } = start({ "GET /public": [{ status: 200, body: session({ payment: payment("requires_customer_action", { next_action: { type: "sdk_handoff", sdk_handoff: { provider: "razorpay", client_payload: {} } } }) }) }] });
    await flush();
    document.head.querySelector<HTMLScriptElement>("script[src*=razorpay]")!.onload!(new Event("load"));
    await flush();
    expect(button(c, "Open the payment form again")).toBeUndefined();
    opened[0].modal.ondismiss();
    await flush();
    expect(c.textContent).toContain("The payment is not finished yet.");
    button(c, "Open the payment form again")!.click();
    await flush();
    expect(opened).toHaveLength(2);
    opened[1].modal.ondismiss();
    button(c, "Try another method")!.click();
    await vi.advanceTimersByTimeAsync(10_000); // polls of the open payment do not take the choice away
    expect(c.querySelector("form.pm-methods")).not.toBeNull();
  });

  it("leaves for the bank once, not again after Back, but again after Pay", async () => {
    const assign = vi.spyOn(nav, "assign").mockImplementation(() => undefined);
    start({ "GET /public": [{ status: 200, body: redirect }] });
    await flush();
    expect(assign).toHaveBeenCalledTimes(1);
    const { c } = start({ "GET /public": [{ status: 200, body: redirect }], "POST /pay": [{ status: 200, body: redirect }] });
    await flush();
    expect(assign).toHaveBeenCalledTimes(1);
    expect(c.querySelector("a")!.textContent).toBe("Continue");
    button(c, "Try another method")!.click();
    submitMethods(c);
    await flush();
    expect(assign).toHaveBeenCalledTimes(2);
  });

  it("says so when no method is available", async () => {
    const onError = vi.fn();
    const { c } = start({ "GET /public": [{ status: 200, body: session({ eligible_methods: [] }) }] }, onError);
    await flush();
    expect(c.querySelector("[role=alert]")!.textContent).toContain("No payment method is available");
    expect(onError).toHaveBeenCalledWith(expect.objectContaining({ code: "no_eligible_methods" }));
  });

  it("shows the real state when Pay is refused", async () => {
    const refused = (code: string): Reply => ({ status: 409, body: { error: { code, message: "no" } } });
    const paid = start({ "GET /public": [{ status: 200, body: session() }, { status: 200, body: session({ status: "complete", payment: payment("succeeded") }) }], "POST /pay": [refused("checkout_session_closed")] });
    await flush();
    submitMethods(paid.c);
    await flush();
    expect(paid.c.textContent).toContain("Payment successful.");
    const closed = start({ "GET /public": [{ status: 200, body: session() }], "POST /pay": [refused("checkout_session_closed")] });
    await flush();
    submitMethods(closed.c);
    await flush();
    expect(closed.c.textContent).toContain("This checkout session is closed.");
    vi.spyOn(nav, "assign").mockImplementation(() => undefined);
    const open = start({ "GET /public": [{ status: 200, body: redirect }], "POST /pay": [refused("state_transition_invalid")] });
    await flush();
    button(open.c, "Try another method")!.click();
    submitMethods(open.c);
    await flush();
    expect(open.c.textContent).toContain("This payment is still open.");
  });
});

describe("mountCheckout", () => {
  it("fetches the public session with client-secret auth and renders methods in order", async () => {
    const c = container();
    const { fn, calls } = scriptedFetch({ "GET /public": [{ status: 200, body: session() }] });
    mountCheckout({ clientSecret: SECRET, publishableKey: "pk_test_abc", container: "#pm", baseUrl: "https://pm.example/", fetch: fn });
    await flush();
    expect(calls[0].url).toBe(`https://pm.example/v1/checkout/sessions/${SID}/public`);
    expect(calls[0].headers["PayMesh-Client-Secret"]).toBe(SECRET);
    expect(calls.every((c) => !c.url.includes("secret"))).toBe(true); // header only, never in a URL
    expect(calls[0].headers.Authorization).toBe("Bearer pk_test_abc");
    const labels = Array.from(c.querySelectorAll("form.pm-methods > fieldset > .pm-option label")).map((l) => l.textContent);
    expect(labels).toEqual(["UPI", "Card", "Net banking", "Wallet"]);
    expect(c.querySelector(".pm-amount strong")!.textContent).toContain("2,500.00");
    expect(c.querySelector("button[type=submit]")!.textContent).toContain("2,500.00");
  });

  it("shows unavailable netbanking banks as disabled with text, not hidden", async () => {
    const c = container();
    const { fn } = scriptedFetch({ "GET /public": [{ status: 200, body: session() }] });
    mountCheckout({ clientSecret: SECRET, container: c, baseUrl: "https://pm.example", fetch: fn });
    await flush();
    const nb = c.querySelector<HTMLInputElement>("input[value=netbanking]")!;
    nb.checked = true;
    nb.dispatchEvent(new Event("change"));
    const options = Array.from(c.querySelectorAll<HTMLOptionElement>("select option"));
    const sbi = options.find((o) => o.value === "SBIN")!;
    expect(sbi.disabled).toBe(true);
    expect(sbi.textContent).toBe("State Bank of India — temporarily unavailable");
    expect(options.find((o) => o.value === "HDFC")!.disabled).toBe(false);
  });

  it("uses Hindi strings for hi-IN", async () => {
    const c = container();
    const { fn } = scriptedFetch({ "GET /public": [{ status: 200, body: session() }] });
    mountCheckout({ clientSecret: SECRET, container: c, locale: "hi-IN", baseUrl: "https://pm.example", fetch: fn });
    await flush();
    expect(c.querySelector("legend")!.textContent).toBe("भुगतान का तरीका चुनें");
    expect(c.querySelector(".pm-checkout")!.getAttribute("lang")).toBe("hi-IN");
  });

  it("pays with an Idempotency-Key and reuses it when retrying the same click", async () => {
    const c = container();
    const netErr = new TypeError("Failed to fetch");
    const { fn, calls } = scriptedFetch({
      "GET /public": [{ status: 200, body: session() }],
      "POST /pay": [
        netErr, netErr, netErr, // first click: 1 request + 2 automatic retries, all network errors
        { status: 503, body: { error: { type: "api_error", code: "service_unavailable", message: "x" } } }, netErr, netErr, // second click
        { status: 422, body: { error: { type: "invalid_request_error", code: "payment_method_not_enabled", message: "no" } } }, // third
        { status: 200, body: session({ payment: payment("processing") }) }, // fourth click
      ],
    });
    mountCheckout({ clientSecret: SECRET, container: c, baseUrl: "https://pm.example", fetch: fn });
    await flush();

    submitMethods(c);
    await vi.advanceTimersByTimeAsync(10_000);
    const pays = () => calls.filter((x) => x.method === "POST");
    expect(pays()).toHaveLength(3);
    const key1 = pays()[0].headers["Idempotency-Key"];
    expect(key1).toMatch(UUID_V4);
    expect(pays().every((p) => p.headers["Idempotency-Key"] === key1)).toBe(true);
    expect(pays()[0].body).toEqual({ payment_method: { type: "upi", upi: { flow: "qr" } } });
    expect(c.querySelector(".pm-methods [role=alert]")!.textContent).toContain("Network problem");

    submitMethods(c); // same method again: same key
    await vi.advanceTimersByTimeAsync(10_000);
    expect(pays()).toHaveLength(6);
    expect(pays().every((p) => p.headers["Idempotency-Key"] === key1)).toBe(true);

    submitMethods(c); // definitive 4xx: key is released afterwards
    await vi.advanceTimersByTimeAsync(10_000);
    expect(pays()).toHaveLength(7);
    expect(pays()[6].headers["Idempotency-Key"]).toBe(key1);

    submitMethods(c);
    await vi.advanceTimersByTimeAsync(0);
    expect(pays()).toHaveLength(8);
    const key2 = pays()[7].headers["Idempotency-Key"];
    expect(key2).toMatch(UUID_V4);
    expect(key2).not.toBe(key1);
  });

  it("renders the next action, polls with 2s→5s backoff, and stops on a terminal status", async () => {
    const c = container();
    const onComplete = vi.fn();
    const qr = { type: "upi_qr", upi_qr: { qr_payload: "upi://pay?pa=m@b&am=2500.00", expires_at: "2026-12-04T10:10:00.000Z" } };
    const pending = session({ payment: payment("requires_customer_action", { next_action: qr }) });
    const { fn, calls } = scriptedFetch({
      "GET /public": [
        { status: 200, body: session() }, // initial load
        { status: 200, body: pending },
        { status: 200, body: pending },
        { status: 200, body: pending },
        { status: 200, body: session({ status: "complete", payment: payment("succeeded") }) },
      ],
      "POST /pay": [{ status: 200, body: pending }],
    });
    mountCheckout({ clientSecret: SECRET, container: c, baseUrl: "https://pm.example", fetch: fn, onComplete });
    await flush();
    submitMethods(c);
    await flush();
    expect(c.querySelector("[data-action=upi_qr] svg")).not.toBeNull();
    const gets = () => calls.filter((x) => x.method === "GET").length;
    expect(gets()).toBe(1);

    await vi.advanceTimersByTimeAsync(1999);
    expect(gets()).toBe(1);
    await vi.advanceTimersByTimeAsync(1); // t=2000
    expect(gets()).toBe(2);
    await vi.advanceTimersByTimeAsync(3000); // +3000
    expect(gets()).toBe(3);
    await vi.advanceTimersByTimeAsync(4500); // +4500
    expect(gets()).toBe(4);
    await vi.advanceTimersByTimeAsync(5000); // capped at 5000
    expect(gets()).toBe(5);

    expect(onComplete).toHaveBeenCalledTimes(1);
    expect(onComplete).toHaveBeenCalledWith({ paymentId: "pay_01", status: "succeeded" });
    expect(c.querySelector(".pm-success")!.textContent).toBe("Payment successful.");
    expect(liveRegion(c).textContent).toBe("Payment successful.");

    await vi.advanceTimersByTimeAsync(60_000);
    expect(gets()).toBe(5); // polling stopped
    expect(onComplete).toHaveBeenCalledTimes(1);
  });

  it("shows the new next action after interactive failover", async () => {
    const c = container();
    const first = session({ payment: payment("requires_customer_action", { next_action: { type: "upi_collect_pending", upi_collect_pending: { vpa_masked: "cu****@ok" } } }) });
    const second = session({ payment: payment("requires_customer_action", { next_action: { type: "upi_qr", upi_qr: { qr_payload: "upi://pay?pa=n@b" } } }) });
    const { fn } = scriptedFetch({ "GET /public": [{ status: 200, body: first }, { status: 200, body: second }] });
    mountCheckout({ clientSecret: SECRET, container: c, baseUrl: "https://pm.example", fetch: fn });
    await flush();
    expect(c.querySelector("[data-action=upi_collect_pending]")).not.toBeNull();
    await vi.advanceTimersByTimeAsync(2000);
    expect(c.querySelector("[data-action=upi_collect_pending]")).toBeNull();
    expect(c.querySelector("[data-action=upi_qr] svg")).not.toBeNull();
    expect(liveRegion(c).textContent).toBe("Your payment needs another step. Please continue below.");
    expect(document.activeElement).toBe(c.querySelector("h2"));
  });

  it("offers 'Try another method' after a failure and stops polling", async () => {
    const c = container();
    const onComplete = vi.fn();
    const { fn, calls } = scriptedFetch({
      "GET /public": [
        { status: 200, body: session({ payment: payment("processing") }) },
        { status: 200, body: session({ payment: payment("failed", { failure_code: "upi_customer_declined" }) }) },
      ],
    });
    mountCheckout({ clientSecret: SECRET, container: c, baseUrl: "https://pm.example", fetch: fn, onComplete });
    await flush();
    await vi.advanceTimersByTimeAsync(2000);
    expect(c.querySelector(".pm-failure")!.textContent).toBe("Payment failed.");
    expect(c.textContent).toContain("Payment was declined in your UPI app.");
    expect(onComplete).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(30_000);
    expect(calls).toHaveLength(2);
    const btn = Array.from(c.querySelectorAll("button")).find((b) => b.textContent === "Try another method")!;
    btn.click();
    expect(c.querySelector("form.pm-methods")).not.toBeNull();
  });

  it("treats an expired session as final and reports it to onComplete", async () => {
    const c = container();
    const onComplete = vi.fn();
    const { fn } = scriptedFetch({ "GET /public": [{ status: 200, body: session({ status: "expired" }) }] });
    mountCheckout({ clientSecret: SECRET, container: c, baseUrl: "https://pm.example", fetch: fn, onComplete });
    await flush();
    expect(c.textContent).toContain("This checkout session has expired.");
    expect(onComplete).toHaveBeenCalledWith({ paymentId: null, status: "expired" });
  });

  it("calls onError with code and request id when the session cannot be loaded", async () => {
    const c = container();
    const onError = vi.fn();
    const { fn } = scriptedFetch({
      "GET /public": [{ status: 404, body: { error: { type: "invalid_request_error", code: "resource_missing", message: "nope", request_id: "req_1" } } }],
    });
    mountCheckout({ clientSecret: SECRET, container: c, baseUrl: "https://pm.example", fetch: fn, onError });
    await flush();
    expect(onError).toHaveBeenCalledWith({ code: "resource_missing", message: "nope", requestId: "req_1", status: 404 });
    expect(c.querySelector("[role=alert]")!.textContent).toBe("We could not load this checkout.");
  });

  it("validates options synchronously", () => {
    container();
    expect(() => mountCheckout({ clientSecret: "bad", container: "#pm" })).toThrow(/clientSecret/);
    expect(() => mountCheckout({ clientSecret: SECRET, container: "#missing" })).toThrow(/container/);
    expect(() => mountCheckout({ clientSecret: SECRET, container: "#pm", publishableKey: "sk_test_x" })).toThrow(/publishableKey/);
  });

  it("destroy() stops polling and clears the container", async () => {
    const c = container();
    const { fn, calls } = scriptedFetch({ "GET /public": [{ status: 200, body: session({ payment: payment("processing") }) }] });
    const handle = mountCheckout({ clientSecret: SECRET, container: c, baseUrl: "https://pm.example", fetch: fn });
    await flush();
    handle.destroy();
    await vi.advanceTimersByTimeAsync(30_000);
    expect(calls).toHaveLength(1);
    expect(c.childNodes).toHaveLength(0);
  });

  it("never injects inline style attributes or HTML", async () => {
    const c = container();
    const { fn } = scriptedFetch({ "GET /public": [{ status: 200, body: session() }] });
    mountCheckout({ clientSecret: SECRET, container: c, baseUrl: "https://pm.example", fetch: fn });
    await flush();
    expect(c.querySelectorAll("[style]")).toHaveLength(0);
    expect(document.querySelectorAll("style:not(:empty)")).toHaveLength(0);
  });
});

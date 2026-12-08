import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { renderNextAction, NEXT_ACTION_TYPES, type ActionContext } from "../src/next-actions";
import { translator } from "../src/i18n";
import { nav } from "../src/nav";
import { ADYEN_SDK, loadScript, providerScripts } from "../src/provider-sdk";
import type { NextAction } from "../src/types";

const ANDROID = { android: true, ios: false, mobile: true };
const DESKTOP = { android: false, ios: false, mobile: false };

function makeCtx(platform = DESKTOP) {
  const disposers: Array<() => void> = [];
  const ctx: ActionContext & { disposers: typeof disposers; announced: string[] } = {
    t: translator("en-IN"),
    platform,
    announced: [],
    disposers,
    announce(m) {
      this.announced.push(m);
    },
    pollNow: vi.fn(),
    onDispose: (fn) => disposers.push(fn),
    submitOtp: vi.fn(async () => undefined),
    resendOtp: vi.fn(async () => undefined),
  };
  return ctx;
}

function mount(na: NextAction, ctx: ActionContext) {
  const el = renderNextAction(na, ctx);
  document.body.appendChild(el);
  return el;
}

beforeEach(() => {
  document.body.textContent = "";
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-04T10:00:00.000Z"));
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("renderNextAction", () => {
  it("covers every next_action type from spec 03 §3.8", () => {
    expect([...NEXT_ACTION_TYPES].sort()).toEqual(
      ["await_otp", "display_bank_transfer", "redirect", "sdk_handoff", "upi_collect_pending", "upi_intent", "upi_qr"].sort(),
    );
  });

  it("upi_intent on Android: deep link plus app-specific links, unsafe schemes dropped", () => {
    const ctx = makeCtx(ANDROID);
    const el = mount(
      {
        type: "upi_intent",
        upi_intent: {
          intent_url: "upi://pay?pa=m@bank&am=2500.00&cu=INR",
          app_specific_urls: {
            phonepe: "phonepe://pay?pa=m@bank",
            google_pay: "tez://upi/pay?pa=m@bank",
            evil: "javascript:alert(1)",
          },
        },
      },
      ctx,
    );
    const links = Array.from(el.querySelectorAll("a"));
    expect(links.map((a) => a.getAttribute("href"))).toEqual([
      "upi://pay?pa=m@bank&am=2500.00&cu=INR",
      "phonepe://pay?pa=m@bank",
      "tez://upi/pay?pa=m@bank",
    ]);
    expect(links[1].textContent).toBe("Pay with PhonePe");
    expect(links[2].textContent).toBe("Pay with Google Pay");
    expect(el.querySelector("svg")).toBeNull();
  });

  it("links sandbox UPI payments to the simulator in test mode only", () => {
    const upi = "upi://pay?am=2500.00&cu=INR&pa=merchant%40sandbox&tr=sbx_pay_0123456789abcdef";
    const link = (el: HTMLElement) => el.querySelector<HTMLAnchorElement>('a[target="_blank"]');
    for (const na of [
      { type: "upi_intent", upi_intent: { intent_url: upi } },
      { type: "upi_qr", upi_qr: { qr_payload: upi } },
    ] as NextAction[]) {
      const a = link(mount(na, { ...makeCtx(), simulatorBase: "http://localhost:8080/" }));
      expect(a?.getAttribute("href")).toBe("http://localhost:8080/sandbox/upi/sbx_pay_0123456789abcdef");
      expect(a?.textContent).toBe("Open the sandbox simulator");
      expect(a?.rel).toBe("noopener");
      expect(link(mount(na, makeCtx()))).toBeNull(); // live mode
    }
    const other = { type: "upi_qr", upi_qr: { qr_payload: "upi://pay?pa=m@bank&tr=order_1" } } as NextAction;
    expect(link(mount(other, { ...makeCtx(), simulatorBase: "http://localhost:8080" }))).toBeNull();
  });

  it("upi_intent on desktop suggests a client-side QR of the intent URL", () => {
    const ctx = makeCtx(DESKTOP);
    const el = mount({ type: "upi_intent", upi_intent: { intent_url: "upi://pay?pa=m@bank&am=1.00" } }, ctx);
    expect(el.textContent).toContain("Scan the QR code");
    const btn = Array.from(el.querySelectorAll("button")).find((b) => b.textContent === "Show QR code")!;
    expect(btn.getAttribute("aria-expanded")).toBe("false");
    btn.click();
    expect(el.querySelector("svg.pm-qr")).not.toBeNull();
    expect(btn.getAttribute("aria-expanded")).toBe("true");
  });

  it("upi_qr renders the QR locally from qr_payload with a countdown to expires_at", () => {
    const ctx = makeCtx();
    const el = mount(
      {
        type: "upi_qr",
        upi_qr: {
          qr_payload: "upi://pay?pa=m@bank&am=2500.00&cu=INR",
          qr_image_url: "https://provider.example/qr.png",
          expires_at: "2026-12-04T10:10:00.000Z",
        },
      },
      ctx,
    );
    const svg = el.querySelector("svg")!;
    expect(svg.getAttribute("aria-label")).toBe("UPI payment QR code");
    expect(el.querySelector("img")).toBeNull(); // payload wins over remote image
    const timer = el.querySelector("[role=timer]")!;
    expect(timer.textContent).toBe("Expires in 10:00");
    vi.advanceTimersByTime(61_000);
    expect(timer.textContent).toBe("Expires in 8:59");
    vi.advanceTimersByTime(600_000);
    expect(timer.textContent).toBe("This request has expired.");
    expect(ctx.announced).toContain("This request has expired.");
    expect(ctx.pollNow).toHaveBeenCalled();
  });

  it("accepts next_action fields flattened onto the object", () => {
    const el = mount({ type: "upi_qr", qr_payload: "upi://pay?pa=x@y" }, makeCtx());
    expect(el.querySelector("svg")).not.toBeNull();
  });

  it("upi_collect_pending shows the masked VPA as text and a countdown", () => {
    const el = mount(
      {
        type: "upi_collect_pending",
        upi_collect_pending: { vpa_masked: "cu****@okbank<img src=x onerror=alert(1)>", expires_at: "2026-12-04T10:05:00.000Z" },
      },
      makeCtx(),
    );
    expect(el.textContent).toContain("cu****@okbank<img src=x onerror=alert(1)>");
    expect(el.querySelector("img")).toBeNull();
    expect(el.querySelector("[role=timer]")!.textContent).toBe("Expires in 5:00");
  });

  it("redirect GET navigates via location", () => {
    const assign = vi.spyOn(nav, "assign").mockImplementation(() => undefined);
    mount({ type: "redirect", redirect: { url: "https://bank.example/auth?x=1", method: "GET" } }, makeCtx());
    vi.runOnlyPendingTimers();
    expect(assign).toHaveBeenCalledWith("https://bank.example/auth?x=1");
  });

  it("redirect refuses non-http(s) URLs", () => {
    const assign = vi.spyOn(nav, "assign").mockImplementation(() => undefined);
    const el = mount({ type: "redirect", redirect: { url: "javascript:alert(1)", method: "GET" } }, makeCtx());
    vi.runOnlyPendingTimers();
    expect(assign).not.toHaveBeenCalled();
    expect(el.querySelector("[role=alert]")).not.toBeNull();
    expect(el.querySelector("a")).toBeNull();
  });

  it("redirect POST builds and auto-submits a form with DOM APIs", () => {
    const submit = vi.spyOn(nav, "submit").mockImplementation(() => undefined);
    const el = mount(
      {
        type: "redirect",
        redirect: {
          url: "https://acs.example/3ds",
          method: "POST",
          form_fields: { PaReq: 'abc"><script>x</script>', MD: "m1", TermUrl: "https://paymesh.example/return" },
        },
      },
      makeCtx(),
    );
    const form = el.querySelector("form")!;
    expect(form.getAttribute("method")).toBe("post");
    expect(form.getAttribute("action")).toBe("https://acs.example/3ds");
    const inputs = Array.from(form.querySelectorAll<HTMLInputElement>("input[type=hidden]"));
    expect(inputs.map((i) => [i.name, i.value])).toEqual([
      ["PaReq", 'abc"><script>x</script>'],
      ["MD", "m1"],
      ["TermUrl", "https://paymesh.example/return"],
    ]);
    expect(form.querySelector("script")).toBeNull();
    vi.runOnlyPendingTimers();
    expect(submit).toHaveBeenCalledWith(form);
  });

  it("sdk_handoff loads the official provider script on demand and calls its SDK with client_payload", async () => {
    const ctx = makeCtx();
    const open = vi.fn();
    let options: Record<string, unknown> = {};
    (window as unknown as Record<string, unknown>).Razorpay = function (this: unknown, o: Record<string, unknown>) {
      options = o;
      return { open };
    };
    const el = mount(
      {
        type: "sdk_handoff",
        sdk_handoff: { provider: "razorpay", client_payload: { key: "rzp_test_123", order_id: "order_X" }, sdk_min_version: "1" },
      },
      ctx,
    );
    expect(el.querySelector(".pm-handoff")!.getAttribute("data-provider")).toBe("razorpay");
    const script = document.head.querySelector<HTMLScriptElement>('script[src="https://checkout.razorpay.com/v1/checkout.js"]')!;
    expect(script).not.toBeNull();
    script.dispatchEvent(new Event("load"));
    await vi.waitFor(() => expect(open).toHaveBeenCalled());
    expect(options.key).toBe("rzp_test_123");
    expect(options.order_id).toBe("order_X");
    (options.handler as () => void)();
    expect(ctx.pollNow).toHaveBeenCalledTimes(1);
    delete (window as unknown as Record<string, unknown>).Razorpay;
  });

  it("sdk_handoff reports unsupported providers without loading anything", async () => {
    const ctx = makeCtx();
    const before = document.head.querySelectorAll("script").length;
    const el = mount({ type: "sdk_handoff", sdk_handoff: { provider: "unknownpay", client_payload: {} } }, ctx);
    await vi.waitFor(() => expect(el.textContent).toContain("could not be loaded"));
    expect(document.head.querySelectorAll("script").length).toBe(before);
  });

  it("maps provider codes to official SDK URLs", () => {
    expect(providerScripts("cashfree", {})!.js).toBe("https://sdk.cashfree.com/js/v3/cashfree.js");
    expect(providerScripts("stripe", {})!.js).toBe("https://js.stripe.com/v3/");
    expect(providerScripts("adyen", { environment: "live-in" }, "5.68.0")).toEqual({
      js: "https://checkoutshopper-live-in.adyen.com/checkoutshopper/sdk/5.68.0/adyen.js",
      css: "https://checkoutshopper-live-in.adyen.com/checkoutshopper/sdk/5.68.0/adyen.css",
      integrity: { js: ADYEN_SDK.js, css: ADYEN_SDK.css },
    });
    expect(providerScripts("adyen", { environment: "evil.com/x" })).toBeNull();
  });

  // ASVS V10.3.2 / V14.2.3: only the pinned Adyen version, the one with known hashes, loads.
  it("loads only the pinned Adyen version", () => {
    expect(ADYEN_SDK.js).toMatch(/^sha384-[A-Za-z0-9+/]{64}$/);
    expect(ADYEN_SDK.css).toMatch(/^sha384-[A-Za-z0-9+/]{64}$/);
    const js = providerScripts("adyen", {})!.js;
    expect(js).toBe(`https://checkoutshopper-test.adyen.com/checkoutshopper/sdk/${ADYEN_SDK.version}/adyen.js`);
    expect(providerScripts("adyen", { sdk_version: ADYEN_SDK.version })!.js).toBe(js);
    for (const min of ["5.0.0", "5.9.12", "5.68.0"]) expect(providerScripts("adyen", {}, min)!.js).toBe(js);
    for (const min of ["5.68.1", "5.100.0", "6.0.0", "latest"]) expect(providerScripts("adyen", {}, min)).toBeNull();
    for (const version of ["5.67.0", "6.1.0", "", 5]) expect(providerScripts("adyen", { sdk_version: version })).toBeNull();
  });

  it("loads the Adyen script and stylesheet with the pinned integrity, never the one from the API", async () => {
    const ctx = makeCtx();
    const create = vi.fn(() => ({ mount: vi.fn() }));
    const AdyenCheckout = vi.fn(async () => ({ create }));
    (window as unknown as Record<string, unknown>).AdyenCheckout = AdyenCheckout;
    mount(
      {
        type: "sdk_handoff",
        sdk_handoff: {
          provider: "adyen",
          client_payload: { environment: "live-au", client_key: "live_X", session_id: "CS1", session_data: "x" }, // as adapters/adyen sends it
          script_integrity: "sha384-" + "A".repeat(64),
        },
      },
      ctx,
    );
    const base = `https://checkoutshopper-live-au.adyen.com/checkoutshopper/sdk/${ADYEN_SDK.version}`;
    const script = document.head.querySelector<HTMLScriptElement>(`script[src="${base}/adyen.js"]`)!;
    const link = document.head.querySelector<HTMLLinkElement>(`link[href="${base}/adyen.css"]`)!;
    expect(script.getAttribute("integrity")).toBe(ADYEN_SDK.js);
    expect(script.getAttribute("crossorigin")).toBe("anonymous");
    expect(link.getAttribute("integrity")).toBe(ADYEN_SDK.css);
    expect(link.getAttribute("crossorigin")).toBe("anonymous");
    script.dispatchEvent(new Event("load"));
    await vi.waitFor(() => expect(create).toHaveBeenCalledWith("dropin"));
    expect(AdyenCheckout).toHaveBeenCalledWith(expect.objectContaining({ session: { id: "CS1", sessionData: "x" } }));
    delete (window as unknown as Record<string, unknown>).AdyenCheckout;
  });

  it("loads evergreen provider scripts without integrity unless the adapter pins one", async () => {
    const integrity = "sha384-" + "B".repeat(64);
    const loads = () => document.head.querySelector<HTMLScriptElement>('script[src="https://js.stripe.com/v3/"]');
    void loadScript("https://js.stripe.com/v3/").catch(() => undefined);
    expect(loads()!.hasAttribute("integrity")).toBe(false);
    expect(loads()!.hasAttribute("crossorigin")).toBe(false);
    loads()!.dispatchEvent(new Event("error")); // drop it from the cache
    await vi.waitFor(() => expect(loads()).toBeNull());
    void loadScript("https://js.stripe.com/v3/", integrity).catch(() => undefined);
    expect(loads()!.getAttribute("integrity")).toBe(integrity);
    expect(loads()!.getAttribute("crossorigin")).toBe("anonymous");
  });

  it("display_bank_transfer lists account details as text", () => {
    const el = mount(
      {
        type: "display_bank_transfer",
        display_bank_transfer: {
          account_number: "2223330001234567",
          ifsc: "UTIB0CCH274",
          reference: "PM-REF-77",
          expires_at: "2026-12-05T10:00:00.000Z",
        },
      },
      makeCtx(),
    );
    const dds = Array.from(el.querySelectorAll("dd")).map((d) => d.textContent);
    expect(dds).toEqual(["2223330001234567", "UTIB0CCH274", "PM-REF-77"]);
    expect(Array.from(el.querySelectorAll("dt")).map((d) => d.textContent)).toEqual(["Account number", "IFSC", "Reference"]);
    expect(el.querySelector("[role=timer]")!.textContent).toBe("Expires in 24:00:00");
  });

  it("await_otp renders an OTP input, validates length and submits", () => {
    const ctx = makeCtx();
    const el = mount({ type: "await_otp", await_otp: { otp_length: 6, resend_after: 30 } }, ctx);
    const input = el.querySelector<HTMLInputElement>("input")!;
    expect(input.getAttribute("autocomplete")).toBe("one-time-code");
    expect(input.getAttribute("maxlength")).toBe("6");
    const label = el.querySelector(`label[for="${input.id}"]`)!;
    expect(label.textContent).toBe("Enter the 6-digit OTP");
    const form = el.querySelector("form")!;
    input.value = "12";
    form.dispatchEvent(new Event("submit", { cancelable: true }));
    expect(ctx.submitOtp).not.toHaveBeenCalled();
    expect(input.getAttribute("aria-invalid")).toBe("true");
    input.value = "123456";
    form.dispatchEvent(new Event("submit", { cancelable: true }));
    expect(ctx.submitOtp).toHaveBeenCalledWith("123456");
    const resend = Array.from(el.querySelectorAll("button")).find((b) => b.textContent!.startsWith("Resend"))!;
    expect(resend.disabled).toBe(true);
    vi.advanceTimersByTime(31_000);
    expect(resend.disabled).toBe(false);
    resend.click();
    expect(ctx.resendOtp).toHaveBeenCalled();
  });

  it("unknown next_action types degrade to a neutral message", () => {
    const el = mount({ type: "future_thing" }, makeCtx());
    expect(el.textContent).toBe("Please complete the payment on the next screen.");
  });

  it("disposers stop countdown timers", () => {
    const ctx = makeCtx();
    const el = mount({ type: "upi_qr", upi_qr: { qr_payload: "upi://pay?pa=a@b", expires_at: "2026-12-04T10:01:00.000Z" } }, ctx);
    ctx.disposers.forEach((d) => d());
    const before = el.querySelector("[role=timer]")!.textContent;
    vi.advanceTimersByTime(5_000);
    expect(el.querySelector("[role=timer]")!.textContent).toBe(before);
  });
});

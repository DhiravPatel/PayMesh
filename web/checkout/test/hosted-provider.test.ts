import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { startProvider } from "../src/hosted";
import { nav } from "../src/nav";

// The page that runs a provider's browser SDK (internal/checkout/provider.go).
const win = window as unknown as Record<string, unknown>;

function page(handoff: unknown): HTMLElement {
  document.body.innerHTML = `<div id="pm-provider"><p id="pm-provider-status"></p><div id="pm-provider-error" hidden></div><div id="pm-provider-mount"></div></div>`;
  const root = document.getElementById("pm-provider")!;
  root.setAttribute("data-handoff", typeof handoff === "string" ? handoff : JSON.stringify(handoff));
  root.setAttribute("data-back", "/checkout/cs_1");
  root.setAttribute("data-done", "/checkout/return/att_1/done");
  return root;
}

async function loaded(src: string): Promise<void> {
  await vi.waitFor(() => expect(document.head.querySelector(`script[src="${src}"]`)).not.toBeNull());
  document.head.querySelector(`script[src="${src}"]`)!.dispatchEvent(new Event("load"));
}

describe("hosted provider page", () => {
  let went: string[];
  beforeEach(() => {
    went = [];
    vi.spyOn(nav, "replace").mockImplementation((u) => void went.push(u));
  });
  afterEach(() => {
    vi.restoreAllMocks();
    for (const k of ["Razorpay", "Cashfree", "Stripe"]) delete win[k];
  });

  it("opens Razorpay without the page's secret in the address and leaves once", async () => {
    let options: Record<string, unknown> = {};
    win.Razorpay = function (this: unknown, o: Record<string, unknown>) {
      options = o;
      return { open: vi.fn() };
    };
    window.history.replaceState(null, "", "/checkout/cs_1/provider/open?client_secret=s3cret");
    const started = startProvider(page({ provider: "razorpay", client_payload: { key: "rzp_test_1", order_id: "order_1" } }));
    expect(window.location.search).toBe("");
    await loaded("https://checkout.razorpay.com/v1/checkout.js");
    await started;
    expect(options).toMatchObject({ key: "rzp_test_1", order_id: "order_1" });
    expect(options).not.toHaveProperty("return_url");
    (options.handler as () => void)();
    (options.modal as { ondismiss(): void }).ondismiss();
    expect(went).toEqual(["/checkout/return/att_1/done"]);
  });

  it("goes back when the customer closes Razorpay", async () => {
    let options: Record<string, unknown> = {};
    win.Razorpay = function (this: unknown, o: Record<string, unknown>) {
      options = o;
      return { open: vi.fn() };
    };
    await startProvider(page({ provider: "razorpay", client_payload: {} }));
    (options.modal as { ondismiss(): void }).ondismiss();
    expect(went).toEqual(["/checkout/cs_1"]);
  });

  it("does not interrupt Cashfree's own redirect", async () => {
    let result: unknown = { redirect: true };
    win.Cashfree = () => ({ checkout: () => Promise.resolve(result) });
    const first = startProvider(page({ provider: "cashfree", client_payload: { payment_session_id: "s", redirect_target: "_self" } }));
    await loaded("https://sdk.cashfree.com/js/v3/cashfree.js");
    await first;
    await new Promise((r) => setTimeout(r));
    expect(went).toEqual([]);
    result = { paymentDetails: {} };
    await startProvider(page({ provider: "cashfree", client_payload: { payment_session_id: "s" } }));
    await vi.waitFor(() => expect(went).toEqual(["/checkout/return/att_1/done"]));
  });

  it("opens Cashfree's approval page for a mandate", async () => {
    const subscriptionsCheckout = vi.fn().mockResolvedValue({ redirect: true });
    const checkout = vi.fn();
    win.Cashfree = () => ({ checkout, subscriptionsCheckout });
    const started = startProvider(page({ provider: "cashfree", client_payload: { subscription_session_id: "sub_1", redirect_target: "_self" } }));
    await loaded("https://sdk.cashfree.com/js/v3/cashfree.js");
    await started;
    expect(subscriptionsCheckout).toHaveBeenCalledWith({ subsSessionId: "sub_1", redirectTarget: "_self" });
    expect(checkout).not.toHaveBeenCalled();
  });

  it("collects new Stripe payments in the Payment Element and shows a decline", async () => {
    const confirmPayment = vi.fn().mockResolvedValueOnce({ error: { message: "Your card was declined." } }).mockResolvedValueOnce({});
    const handleNextAction = vi.fn().mockResolvedValue({});
    win.Stripe = () => ({ confirmPayment, handleNextAction, elements: () => ({ create: () => ({ mount: vi.fn(), destroy: vi.fn() }) }) });
    const started = startProvider(page({ provider: "stripe", client_payload: { client_secret: "pi_1_secret_1", publishable_key: "pk_test_1" } }));
    await loaded("https://js.stripe.com/v3/");
    await started;
    expect(handleNextAction).not.toHaveBeenCalled();
    const button = document.querySelector<HTMLButtonElement>("#pm-provider-mount button")!;
    button.click();
    await vi.waitFor(() => expect(document.querySelector("#pm-provider-mount [role=alert]")!.textContent).toBe("Your card was declined."));
    expect(confirmPayment.mock.calls[0][0].confirmParams.return_url).toBe(window.location.origin + "/checkout/return/att_1/done");
    expect(went).toEqual([]);
    button.click();
    await vi.waitFor(() => expect(went).toEqual(["/checkout/return/att_1/done"]));

    // A payment that already has its card only needs the bank's step.
    await startProvider(page({ provider: "stripe", client_payload: { client_secret: "pi_2_secret_1", next_action_type: "use_stripe_sdk" } }));
    expect(handleNextAction).toHaveBeenCalledWith({ clientSecret: "pi_2_secret_1" });
  });

  it("explains itself when the SDK cannot run", async () => {
    for (const bad of ["not json", { provider: "unknownpay", client_payload: {} }]) {
      await startProvider(page(bad));
      expect(document.getElementById("pm-provider-error")!.hidden).toBe(false);
      expect(document.getElementById("pm-provider-status")!.hidden).toBe(true);
    }
    expect(went).toEqual([]);
  });
});

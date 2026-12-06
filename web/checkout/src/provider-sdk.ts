/*
 * Provider SDK hand-off (`next_action.type === "sdk_handoff"`).
 *
 * Some providers require their own browser SDK to collect card details or to run 3DS /
 * a provider checkout (spec 03 §3.8, 13 §13.4). This module is deliberately isolated from the
 * rest of checkout.js:
 *
 *  - Provider scripts are loaded on demand only, from a fixed allowlist of official URLs below
 *    (never from a URL supplied by the API), so they do not count against the core bundle size.
 *  - Each provider renders into its own container element created by the caller; we never give
 *    a provider SDK access to our DOM beyond that element.
 *  - `client_payload` is opaque and provider-specific. The fields documented per provider below
 *    are what the PayMesh adapter is expected to put there; all are documented by the provider
 *    as safe for the browser (REQ-NA-001). No secret keys ever reach this code.
 *  - Provider callbacks are NOT trusted as payment results. When a provider SDK reports that it
 *    finished, we only use that as a signal to poll PayMesh immediately; the payment status always
 *    comes from PayMesh.
 *
 * Optional integrity: when the next action carries `script_integrity` (an SRI hash pinned by the
 * PayMesh adapter for a versioned provider URL), the script is loaded with `integrity` and
 * `crossorigin="anonymous"`. Evergreen provider URLs (Razorpay, Cashfree, Stripe) do not publish
 * SRI hashes, so they load without it.
 */

export interface HandoffCallbacks {
  /** Provider flow finished (successfully or not): poll PayMesh now. */
  onDone(): void;
  /** Customer dismissed the provider UI. */
  onCancel(): void;
  /** The provider SDK failed to load or threw. */
  onError(err: Error): void;
}

type Payload = Record<string, unknown>;
type AnyFn = (...args: unknown[]) => unknown;
type ProviderWindow = Window & Record<string, unknown>;

const DEFAULT_ADYEN_VERSION = "5.68.0";

/** Official script URLs per provider code. */
export function providerScripts(provider: string, payload: Payload, sdkMinVersion?: string): { js: string; css?: string } | null {
  switch (provider) {
    case "razorpay":
      return { js: "https://checkout.razorpay.com/v1/checkout.js" };
    case "cashfree":
      return { js: "https://sdk.cashfree.com/js/v3/cashfree.js" };
    case "stripe":
      return { js: "https://js.stripe.com/v3/" };
    case "adyen": {
      // Adyen Web Drop-in is versioned; the host encodes the environment
      // (test, live, live-us, live-au, live-apse, live-in).
      const env = typeof payload.environment === "string" ? payload.environment : "test";
      const version = typeof payload.sdk_version === "string" ? payload.sdk_version : sdkMinVersion || DEFAULT_ADYEN_VERSION;
      if (!/^(test|live(-[a-z]{2,4})?)$/.test(env) || !/^\d+\.\d+\.\d+$/.test(version)) return null;
      const base = `https://checkoutshopper-${env}.adyen.com/checkoutshopper/sdk/${version}`;
      return { js: `${base}/adyen.js`, css: `${base}/adyen.css` };
    }
    default:
      return null;
  }
}

const loaded = new Map<string, Promise<void>>();

/** Loads a script once (cached by URL). Exported for tests. */
export function loadScript(src: string, integrity?: string): Promise<void> {
  const cached = loaded.get(src);
  if (cached) return cached;
  const p = new Promise<void>((resolve, reject) => {
    const s = document.createElement("script");
    s.src = src;
    s.async = true;
    if (integrity && /^sha(256|384|512)-[A-Za-z0-9+/=]+$/.test(integrity)) {
      s.integrity = integrity;
      s.crossOrigin = "anonymous";
    }
    s.onload = () => resolve();
    s.onerror = () => {
      loaded.delete(src);
      s.remove();
      reject(new Error(`failed to load ${src}`));
    };
    document.head.appendChild(s);
  });
  loaded.set(src, p);
  return p;
}

function loadStylesheet(href: string): void {
  const existing = document.querySelectorAll("link[data-paymesh-provider-css]");
  for (let i = 0; i < existing.length; i++) if (existing[i].getAttribute("data-paymesh-provider-css") === href) return;
  const l = document.createElement("link");
  l.rel = "stylesheet";
  l.href = href;
  l.setAttribute("data-paymesh-provider-css", href);
  document.head.appendChild(l);
}

function global(name: string): AnyFn | undefined {
  const v = (window as unknown as ProviderWindow)[name];
  return typeof v === "function" ? (v as AnyFn) : undefined;
}

/**
 * Runs the provider SDK inside `mount`. Resolves with a disposer once the provider UI is shown.
 */
export async function runHandoff(
  mount: HTMLElement,
  fields: Record<string, unknown>,
  cb: HandoffCallbacks,
): Promise<() => void> {
  const provider = String(fields.provider || "");
  const payload = (fields.client_payload && typeof fields.client_payload === "object" ? fields.client_payload : {}) as Payload;
  const scripts = providerScripts(provider, payload, typeof fields.sdk_min_version === "string" ? fields.sdk_min_version : undefined);
  if (!scripts) throw new Error(`unsupported provider SDK: ${provider || "(none)"}`);
  if (scripts.css) loadStylesheet(scripts.css);
  await loadScript(scripts.js, typeof fields.script_integrity === "string" ? fields.script_integrity : undefined);

  switch (provider) {
    case "razorpay":
      return razorpay(payload, cb);
    case "cashfree":
      return cashfree(mount, payload, cb);
    case "stripe":
      return stripe(mount, payload, cb);
    default:
      return adyen(mount, payload, cb);
  }
}

/**
 * Razorpay Standard Checkout. client_payload: the Razorpay checkout options, i.e. `key`
 * (public key id), `order_id`, `amount`, `currency`, optional `name`, `description`, `prefill`,
 * `method`… Razorpay renders its own modal.
 */
function razorpay(payload: Payload, cb: HandoffCallbacks): () => void {
  const Razorpay = global("Razorpay");
  if (!Razorpay) throw new Error("Razorpay SDK unavailable");
  const options = {
    ...payload,
    handler: () => cb.onDone(),
    modal: { ...((payload.modal as object) || {}), ondismiss: () => cb.onCancel() },
  };
  const rzp = new (Razorpay as unknown as new (o: unknown) => { open(): void; close?(): void })(options);
  rzp.open();
  return () => {
    try {
      rzp.close?.();
    } catch {
      /* already closed */
    }
  };
}

/**
 * Cashfree JS SDK v3. client_payload: `payment_session_id`, `mode` ("sandbox" | "production"),
 * optional `redirect_target` ("_modal" default, "_self", or "inline" to render in `mount`).
 */
async function cashfree(mount: HTMLElement, payload: Payload, cb: HandoffCallbacks): Promise<() => void> {
  const Cashfree = global("Cashfree");
  if (!Cashfree) throw new Error("Cashfree SDK unavailable");
  const cf = Cashfree({ mode: payload.mode === "production" ? "production" : "sandbox" }) as {
    checkout(o: unknown): Promise<unknown>;
  };
  const target = payload.redirect_target === "inline" ? mount : payload.redirect_target === "_self" ? "_self" : "_modal";
  cf.checkout({ paymentSessionId: payload.payment_session_id, redirectTarget: target })
    .then(() => cb.onDone()) // result (success or error) is confirmed by polling PayMesh
    .catch((e: Error) => cb.onError(e));
  return () => undefined;
}

/**
 * Stripe.js v3. client_payload: `publishable_key`, `client_secret` (PaymentIntent client secret,
 * documented by Stripe as browser-safe), optional `stripe_account`, optional `return_url`, and
 * `mode`: "next_action" (default: 3DS or other action via stripe.handleNextAction) or
 * "payment_element" (collect payment details with the Payment Element, then confirmPayment).
 */
async function stripe(mount: HTMLElement, payload: Payload, cb: HandoffCallbacks): Promise<() => void> {
  const Stripe = global("Stripe");
  if (!Stripe) throw new Error("Stripe.js unavailable");
  type StripeLike = {
    handleNextAction(o: unknown): Promise<{ error?: { message?: string } }>;
    elements(o: unknown): { create(t: string, o?: unknown): { mount(el: HTMLElement): void; destroy(): void } };
    confirmPayment(o: unknown): Promise<{ error?: { message?: string } }>;
  };
  const s = Stripe(
    payload.publishable_key,
    typeof payload.stripe_account === "string" ? { stripeAccount: payload.stripe_account } : undefined,
  ) as StripeLike;
  if (payload.mode !== "payment_element") {
    s.handleNextAction({ clientSecret: payload.client_secret })
      .then(() => cb.onDone())
      .catch((e: Error) => cb.onError(e));
    return () => undefined;
  }
  const elements = s.elements({ clientSecret: payload.client_secret });
  const pe = elements.create("payment");
  const host = document.createElement("div");
  mount.appendChild(host);
  pe.mount(host);
  const btn = document.createElement("button");
  btn.type = "button";
  btn.className = "pm-btn pm-btn-block";
  btn.textContent = typeof payload.submit_label === "string" ? payload.submit_label : "Pay";
  btn.addEventListener("click", () => {
    btn.disabled = true;
    s.confirmPayment({
      elements,
      redirect: "if_required",
      confirmParams: typeof payload.return_url === "string" ? { return_url: payload.return_url } : {},
    })
      .then((r) => {
        btn.disabled = false;
        if (!r.error) cb.onDone();
      })
      .catch((e: Error) => {
        btn.disabled = false;
        cb.onError(e);
      });
  });
  mount.appendChild(btn);
  return () => pe.destroy();
}

/**
 * Adyen Web Drop-in (v5 global `AdyenCheckout`, or v6 `AdyenWeb`). client_payload:
 * `environment`, `client_key`, `session` ({ id, sessionData }), optional `action` (an Adyen
 * action object to handle instead of the Drop-in), optional `locale`, optional `sdk_version`.
 */
async function adyen(mount: HTMLElement, payload: Payload, cb: HandoffCallbacks): Promise<() => void> {
  const config = {
    environment: payload.environment || "test",
    clientKey: payload.client_key,
    session: payload.session,
    locale: payload.locale,
    onPaymentCompleted: () => cb.onDone(),
    onPaymentFailed: () => cb.onDone(),
    onError: (e: Error) => cb.onError(e instanceof Error ? e : new Error(String(e))),
  };
  type Component = { mount(el: HTMLElement): unknown; unmount?(): void };
  const host = document.createElement("div");
  mount.appendChild(host);
  let component: Component;
  const web = (window as unknown as ProviderWindow).AdyenWeb as
    | { AdyenCheckout: AnyFn; Dropin: new (c: unknown) => Component; createComponent?: AnyFn }
    | undefined;
  if (web && typeof web.AdyenCheckout === "function") {
    // Adyen Web v6
    const checkout = (await web.AdyenCheckout(config)) as { createFromAction(a: unknown): Component };
    component = payload.action ? checkout.createFromAction(payload.action) : new web.Dropin(checkout);
  } else {
    // Adyen Web v5
    const AdyenCheckout = global("AdyenCheckout");
    if (!AdyenCheckout) throw new Error("Adyen Web unavailable");
    const checkout = (await AdyenCheckout(config)) as { create(t: string): Component; createFromAction(a: unknown): Component };
    component = payload.action ? checkout.createFromAction(payload.action) : checkout.create("dropin");
  }
  component.mount(host);
  return () => component.unmount?.();
}

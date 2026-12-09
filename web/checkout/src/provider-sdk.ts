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
 * Integrity (ASVS V10.3.2, V14.2.3): Adyen's versioned files are pinned below (ADYEN_SDK) and
 * always load with `integrity` and `crossorigin="anonymous"`, so a file changed at the CDN does
 * not run. Razorpay, Cashfree and Stripe serve evergreen URLs that change without notice and
 * publish no SRI hashes, so their scripts load without one, unless the next action carries
 * `script_integrity` (an SRI hash pinned by the PayMesh adapter for a versioned URL).
 */

export interface HandoffCallbacks {
  /** Provider flow finished: poll PayMesh now. `unfinished`: without a payment, as far as the SDK knows. */
  onDone(unfinished?: boolean): void;
  /** Customer dismissed the provider UI. */
  onCancel(): void;
  /** The provider SDK failed to load or threw. */
  onError(err: Error): void;
}

type Payload = Record<string, unknown>;
type AnyFn = (...args: unknown[]) => unknown;
type ProviderWindow = Window & Record<string, unknown>;

/**
 * The Adyen Web version checkout.js loads, with the SRI hashes of its two files. Adyen serves
 * the same files from every environment (test, live, live-us, live-au, live-apse, live-in);
 * the hashes were computed from all six CDN hosts and equal the ones Adyen publishes for 5.68.0
 * (https://docs.adyen.com/online-payments/release-notes/?integration_type=web). To upgrade,
 * change the version and both hashes together.
 */
export const ADYEN_SDK = {
  version: "5.68.0",
  js: "sha384-U9GX6Oa3W024049K86PYG36/jHjkvUqsRd8Y9cF1CmB92sm4tnjxDXF/tkdcsk6k",
  css: "sha384-gpOE6R0K50VgXe6u/pyjzkKl4Kr8hXu93KUCTmC4LqbO9mpoGUYsrmeVLcp2eejn",
};

const SEMVER = /^\d+\.\d+\.\d+$/;

/** Compares two x.y.z versions numerically: negative, zero or positive. */
function compareVersions(a: string, b: string): number {
  const x = a.split(".").map(Number);
  const y = b.split(".").map(Number);
  for (let i = 0; i < 3; i++) if (x[i] !== y[i]) return x[i] - y[i];
  return 0;
}

/**
 * Whether the pinned Adyen version satisfies the next action. Only the pinned version can load
 * with integrity, so a request for another exact version (`sdk_version`) or a newer minimum
 * (`sdk_min_version`) is refused rather than loaded unverified. PayMesh's Adyen adapter sends
 * neither, so today every Adyen payment uses the pinned version.
 */
function adyenVersionSupported(payload: Payload, sdkMinVersion?: string): boolean {
  const exact = payload.sdk_version;
  if (exact !== undefined && exact !== null && exact !== ADYEN_SDK.version) return false;
  if (!sdkMinVersion) return true;
  return SEMVER.test(sdkMinVersion) && compareVersions(sdkMinVersion, ADYEN_SDK.version) <= 0;
}

export interface ProviderScripts {
  js: string;
  css?: string;
  /** SRI hashes of the files above, for pinned versions. */
  integrity?: { js: string; css: string };
}

/** Official script URLs per provider code. */
export function providerScripts(provider: string, payload: Payload, sdkMinVersion?: string): ProviderScripts | null {
  switch (provider) {
    case "razorpay":
      return { js: "https://checkout.razorpay.com/v1/checkout.js" };
    case "cashfree":
      return { js: "https://sdk.cashfree.com/js/v3/cashfree.js" };
    case "stripe":
      return { js: "https://js.stripe.com/v3/" };
    case "adyen": {
      // The host encodes the environment (test, live, live-us, live-au, live-apse, live-in).
      const env = typeof payload.environment === "string" ? payload.environment : "test";
      if (!/^(test|live(-[a-z]{2,4})?)$/.test(env) || !adyenVersionSupported(payload, sdkMinVersion)) return null;
      const base = `https://checkoutshopper-${env}.adyen.com/checkoutshopper/sdk/${ADYEN_SDK.version}`;
      return {
        js: `${base}/adyen.js`,
        css: `${base}/adyen.css`,
        integrity: { js: ADYEN_SDK.js, css: ADYEN_SDK.css },
      };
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
      s.setAttribute("integrity", integrity);
      s.setAttribute("crossorigin", "anonymous"); // SRI needs a CORS response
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

function loadStylesheet(href: string, integrity?: string): void {
  const existing = document.querySelectorAll("link[data-paymesh-provider-css]");
  for (let i = 0; i < existing.length; i++) if (existing[i].getAttribute("data-paymesh-provider-css") === href) return;
  const l = document.createElement("link");
  l.rel = "stylesheet";
  if (integrity) {
    l.setAttribute("integrity", integrity);
    l.setAttribute("crossorigin", "anonymous");
  }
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
  if (scripts.css) loadStylesheet(scripts.css, scripts.integrity?.css);
  // A pinned hash always wins over one from the next action.
  const integrity = scripts.integrity?.js ?? (typeof fields.script_integrity === "string" ? fields.script_integrity : undefined);
  await loadScript(scripts.js, integrity);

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
    subscriptionsCheckout(o: unknown): Promise<unknown>;
  };
  const target = payload.redirect_target === "inline" ? mount : payload.redirect_target === "_self" ? "_self" : "_modal";
  // A subscription session is the approval of a mandate.
  (payload.subscription_session_id
    ? cf.subscriptionsCheckout({ subsSessionId: payload.subscription_session_id, redirectTarget: target })
    : cf.checkout({ paymentSessionId: payload.payment_session_id, redirectTarget: target })
  )
    // The result (success or error) is confirmed by polling PayMesh. `redirect`: the browser is
    // on its way to Cashfree's page, and nothing here may stop it.
    .then((r) => {
      const { redirect, error } = (r || {}) as { redirect?: boolean; error?: unknown };
      if (!redirect) cb.onDone(!!error);
    })
    .catch((e: Error) => cb.onError(e));
  return () => undefined;
}

/**
 * Stripe.js v3. client_payload: `publishable_key`, `client_secret` (PaymentIntent client secret,
 * documented by Stripe as browser-safe), optional `stripe_account` and `return_url`. With
 * `next_action_type` the PaymentIntent already has a payment method and waits for 3DS or another
 * action (stripe.handleNextAction). Otherwise the Payment Element collects the payment details and
 * confirmPayment pays. `mode` ("next_action" or "payment_element") overrides that.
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
  if (payload.mode ? payload.mode !== "payment_element" : !!payload.next_action_type) {
    s.handleNextAction({ clientSecret: payload.client_secret })
      .then((r) => cb.onDone(!!r?.error))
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
  const failed = document.createElement("p");
  failed.className = "pm-error";
  failed.setAttribute("role", "alert");
  btn.addEventListener("click", () => {
    btn.disabled = true;
    failed.textContent = "";
    s.confirmPayment({
      elements,
      redirect: "if_required",
      // Where a method that leaves the page comes back to: checkout.js resumes there.
      confirmParams: { return_url: typeof payload.return_url === "string" ? payload.return_url : window.location.href },
    })
      .then((r) => {
        btn.disabled = false;
        if (r.error) failed.textContent = r.error.message || "The payment could not be completed.";
        else cb.onDone();
      })
      .catch((e: Error) => {
        btn.disabled = false;
        cb.onError(e);
      });
  });
  mount.appendChild(btn);
  mount.appendChild(failed);
  return () => pe.destroy();
}

/**
 * Adyen Web Drop-in (v5 global `AdyenCheckout`, or v6 `AdyenWeb`). client_payload:
 * `environment`, `client_key`, `session_id` and `session_data` (or `session`: { id, sessionData }), optional `action` (an Adyen
 * action object to handle instead of the Drop-in), optional `locale`, optional `sdk_version`
 * (accepted only when it is the pinned ADYEN_SDK.version).
 */
async function adyen(mount: HTMLElement, payload: Payload, cb: HandoffCallbacks): Promise<() => void> {
  const config = {
    environment: payload.environment || "test",
    clientKey: payload.client_key,
    session: payload.session ?? (payload.session_id ? { id: payload.session_id, sessionData: payload.session_data } : undefined),
    locale: payload.locale,
    onPaymentCompleted: () => cb.onDone(),
    onPaymentFailed: () => cb.onDone(true),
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

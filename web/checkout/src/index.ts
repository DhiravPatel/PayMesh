/**
 * checkout.js entry point: exposes `window.PayMesh.checkout(options)` (spec 13.4).
 *
 *   <div id="paymesh-checkout"></div>
 *   <script src="https://<paymesh-host>/checkout/v1/checkout.js" integrity="sha384-..." crossorigin="anonymous"></script>
 *   <script>
 *     PayMesh.checkout({
 *       publishableKey: "pk_test_...",          // optional
 *       clientSecret: "<checkout session client_secret from your backend>",
 *       container: "#paymesh-checkout",
 *       locale: "en-IN",                        // or "hi-IN"
 *       onComplete: ({ paymentId, status }) => {
 *         // HINT ONLY. Confirm on your server (GET /v1/payments/{id} or a verified webhook)
 *         // before fulfilling the order.
 *       },
 *       onError: ({ code, message, requestId }) => {},
 *     });
 *   </script>
 */

import { VERSION } from "./api";
import { mountCheckout } from "./checkout";
import type { CheckoutHandle, CheckoutOptions } from "./types";

// Default base URL: the origin checkout.js itself was served from (the PayMesh host).
const scriptOrigin: string | undefined = (() => {
  try {
    const s = document.currentScript as HTMLScriptElement | null;
    return s && s.src ? new URL(s.src).origin : undefined;
  } catch {
    return undefined;
  }
})();

export function checkout(options: CheckoutOptions): CheckoutHandle {
  if (!options || typeof options !== "object") throw new TypeError("PayMesh.checkout: options required");
  return mountCheckout({ ...options, baseUrl: options.baseUrl || scriptOrigin });
}

const w = window as unknown as { PayMesh?: Record<string, unknown> };
w.PayMesh = Object.assign(w.PayMesh || {}, { checkout, version: VERSION });

/** Wire types for the browser-facing checkout endpoints (docs/dev/IMPLEMENTATION_NOTES.md §6). */

export interface Bank {
  code: string;
  name: string;
  available: boolean;
}

export interface EligibleMethod {
  type: string;
  flows?: string[];
  banks?: Bank[];
}

/**
 * next_action (spec 03 §3.8). The wire shape nests the fields under a key named after the type,
 * e.g. `{ "type": "upi_intent", "upi_intent": { "intent_url": "upi://..." } }`. Readers use
 * `actionFields()` which also accepts the fields flattened onto the object.
 */
export interface NextAction {
  type: string;
  [key: string]: unknown;
}

export interface PublicPayment {
  id: string;
  status: string;
  next_action?: NextAction;
  failure_code?: string;
  outcome_uncertain?: boolean;
}

export interface PublicSession {
  id: string;
  object: string;
  status: string; // open | complete | expired | cancelled (unknown values tolerated)
  amount: number;
  currency: string;
  order_id?: string;
  allowed_methods?: string[];
  method_order?: string[];
  eligible_methods?: EligibleMethod[];
  payment?: PublicPayment | null;
  return_url?: string;
  ui?: { locale?: string; mode?: string; theme?: { primary_color?: string } };
  expires_at?: string;
  livemode?: boolean;
}

export interface CompleteResult {
  paymentId: string | null;
  status: string;
}

export interface CheckoutErrorInfo {
  code: string;
  message: string;
  requestId?: string;
  status?: number;
}

export interface CheckoutOptions {
  /** Optional publishable key (`pk_test_...` / `pk_live_...`). */
  publishableKey?: string;
  /** Checkout session client secret (`cs_<id>_secret_<x>`) from your backend. */
  clientSecret: string;
  /** CSS selector or element to render into. */
  container: string | HTMLElement;
  /** `en-IN` (default) or `hi-IN`. */
  locale?: string;
  /** Session ID; derived from the client secret when omitted. */
  sessionId?: string;
  /** PayMesh base URL; defaults to the origin checkout.js was loaded from. */
  baseUrl?: string;
  /**
   * Called once the checkout reaches a final state for the customer. This is a HINT only:
   * confirm the payment on your server (GET /v1/payments/{id} or a verified webhook) before
   * fulfilling the order.
   */
  onComplete?: (result: CompleteResult) => void;
  /** Called on errors that stop the checkout (invalid secret, session not found, network). */
  onError?: (error: CheckoutErrorInfo) => void;
  /** Optional stylesheet URL to use instead of the built-in styles (CSP-friendly <link>). */
  stylesheetUrl?: string;
  /** Optional fetch implementation (defaults to window.fetch). */
  fetch?: typeof fetch;
}

export interface CheckoutHandle {
  /** Re-fetch the session immediately. */
  refresh(): void;
  /** Stop polling, remove listeners and clear the container. */
  destroy(): void;
}

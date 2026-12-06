/** Browser client for the checkout session endpoints (client secret + optional publishable key). */

import type { PublicSession, PublicPayment } from "./types";

declare const __PAYMESH_CHECKOUT_VERSION__: string;
export const VERSION: string =
  typeof __PAYMESH_CHECKOUT_VERSION__ === "string" ? __PAYMESH_CHECKOUT_VERSION__ : "0.0.0-dev";

export class CheckoutApiError extends Error {
  constructor(
    message: string,
    readonly status: number, // 0 = network failure
    readonly code: string,
    readonly requestId?: string,
    readonly retryable: boolean = false,
  ) {
    super(message);
    this.name = "CheckoutApiError";
  }

  /** True when the same request may be retried with the same Idempotency-Key. */
  get transient(): boolean {
    return (
      this.status === 0 ||
      this.status === 429 ||
      this.status >= 500 ||
      (this.status === 409 && this.code === "idempotency_request_in_progress")
    );
  }
}

export interface ApiConfig {
  baseUrl: string;
  sessionId: string;
  clientSecret: string;
  publishableKey?: string;
  fetchImpl: typeof fetch;
}

export class CheckoutApi {
  constructor(private readonly cfg: ApiConfig) {}

  private url(suffix: string): string {
    const base = this.cfg.baseUrl.replace(/\/+$/, "");
    return `${base}/v1/checkout/sessions/${encodeURIComponent(this.cfg.sessionId)}${suffix}`;
  }

  private headers(extra?: Record<string, string>): Record<string, string> {
    const h: Record<string, string> = {
      Accept: "application/json",
      "PayMesh-Client-Secret": this.cfg.clientSecret,
      "PayMesh-Client": `checkout.js/${VERSION}`,
      ...extra,
    };
    if (this.cfg.publishableKey) h.Authorization = `Bearer ${this.cfg.publishableKey}`;
    return h;
  }

  private async request(method: string, suffix: string, body?: unknown, extra?: Record<string, string>): Promise<unknown> {
    let res: Response;
    try {
      res = await this.cfg.fetchImpl(this.url(suffix), {
        method,
        headers: this.headers(body === undefined ? extra : { "Content-Type": "application/json", ...extra }),
        body: body === undefined ? undefined : JSON.stringify(body),
        credentials: "omit",
        cache: "no-store",
      });
    } catch (e) {
      throw new CheckoutApiError((e as Error)?.message || "network error", 0, "network_error", undefined, true);
    }
    const requestId = res.headers.get("PayMesh-Request-Id") || undefined;
    let json: unknown = null;
    try {
      json = await res.json();
    } catch {
      json = null;
    }
    if (!res.ok) {
      const err = (json as { error?: Record<string, unknown> } | null)?.error || {};
      throw new CheckoutApiError(
        typeof err.message === "string" ? err.message : `HTTP ${res.status}`,
        res.status,
        typeof err.code === "string" ? err.code : `http_${res.status}`,
        (typeof err.request_id === "string" ? err.request_id : undefined) || requestId,
        err.retryable === true,
      );
    }
    return json;
  }

  async getSession(): Promise<PublicSession> {
    return (await this.request("GET", "/public")) as PublicSession;
  }

  /**
   * Starts payment with the selected method. The response may be the public session or a
   * payment object; both are normalised to a public session by the caller.
   */
  async pay(paymentMethod: unknown, idempotencyKey: string): Promise<PublicSession | PublicPayment> {
    return (await this.request("POST", "/pay", { payment_method: paymentMethod }, { "Idempotency-Key": idempotencyKey })) as
      | PublicSession
      | PublicPayment;
  }

  /**
   * Submits an OTP for an `await_otp` next action.
   * NOTE: the route is not yet defined in the API notes; `/otp` is the assumed path.
   */
  async submitOtp(body: { otp?: string; resend?: boolean }, idempotencyKey: string): Promise<PublicSession | PublicPayment> {
    return (await this.request("POST", "/otp", body, { "Idempotency-Key": idempotencyKey })) as PublicSession | PublicPayment;
  }
}

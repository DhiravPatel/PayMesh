/**
 * Typed errors (spec 13.1 #6). Every API error carries the fields of the error envelope
 * (04 §4.2) plus the HTTP status, response headers and raw body.
 */

/** The `provider` member of the error envelope (present only for provider-originated errors). */
export interface ProviderErrorInfo {
  code?: string;
  connection_id?: string;
  provider_code?: string;
  raw_code?: string;
  [key: string]: unknown;
}

/** Parsed `error` member of an error response. */
export interface ErrorBody {
  type?: string;
  code?: string;
  message?: string;
  param?: string;
  request_id?: string;
  retryable?: boolean;
  doc_url?: string;
  provider?: ProviderErrorInfo | null;
  details?: Record<string, unknown>;
  [key: string]: unknown;
}

export interface PayMeshErrorInit {
  message: string;
  type?: string;
  code?: string;
  param?: string;
  requestId?: string;
  retryable?: boolean;
  statusCode?: number;
  docUrl?: string;
  provider?: ProviderErrorInfo | null;
  details?: Record<string, unknown>;
  raw?: unknown;
  rawBody?: string;
  headers?: Headers;
  cause?: unknown;
}

/** Base class of every error thrown by the SDK. */
export class PayMeshError extends Error {
  /** Error type from the envelope, e.g. `invalid_request_error`. */
  readonly type: string | undefined;
  /** Machine-readable error code, e.g. `amount_invalid` (04 §4.12). */
  readonly code: string | undefined;
  /** The request parameter the error relates to, if any. */
  readonly param: string | undefined;
  /** `request_id` from the body, falling back to the `PayMesh-Request-Id` header. */
  readonly requestId: string | undefined;
  /** Whether retrying the same request (same Idempotency-Key) may succeed. */
  readonly retryable: boolean;
  /** HTTP status code (undefined for connection errors and signature errors). */
  readonly statusCode: number | undefined;
  readonly docUrl: string | undefined;
  readonly provider: ProviderErrorInfo | null | undefined;
  readonly details: Record<string, unknown> | undefined;
  /** The parsed response body (whole JSON document), if any. */
  readonly raw: unknown;
  /** The raw response body text, if any. */
  readonly rawBody: string | undefined;
  /** Response headers, if any. */
  readonly headers: Headers | undefined;

  constructor(init: PayMeshErrorInit) {
    super(init.message, init.cause !== undefined ? { cause: init.cause } : undefined);
    this.name = new.target.name;
    this.type = init.type;
    this.code = init.code;
    this.param = init.param;
    this.requestId = init.requestId;
    this.retryable = init.retryable ?? false;
    this.statusCode = init.statusCode;
    this.docUrl = init.docUrl;
    this.provider = init.provider;
    this.details = init.details;
    this.raw = init.raw;
    this.rawBody = init.rawBody;
    this.headers = init.headers;
  }
}

/** 400/404/409/413/422 `invalid_request_error` (validation, not found, state conflicts). */
export class InvalidRequestError extends PayMeshError {}
/** 401 `authentication_error`: bad, expired or revoked key; `mfa_required`. */
export class AuthenticationError extends PayMeshError {}
/** 403 `permission_error`: key lacks scope, user lacks role. */
export class PermissionError extends PayMeshError {}
/** 429 `rate_limit_error`. Honour `retryAfter` (seconds) if you retry yourself. */
export class RateLimitError extends PayMeshError {
  /** Parsed `Retry-After` header in seconds, if present. */
  get retryAfter(): number | undefined {
    const v = this.headers?.get("retry-after");
    if (v == null) return undefined;
    const n = Number(v);
    return Number.isFinite(n) ? n : undefined;
  }
}
/**
 * Idempotency failures: `idempotency_key_reused` (422), `idempotency_request_in_progress` (409),
 * `idempotency_key_required` (400).
 */
export class IdempotencyError extends PayMeshError {}
/** 402 `payment_error` (e.g. `risk_blocked`, or declines when `decline_as_error` is on). */
export class PaymentError extends PayMeshError {}
/** 5xx `api_error` / `provider_error`, or any unrecognised error response. */
export class APIError extends PayMeshError {}
/** The request never produced an HTTP response (DNS, connection refused/reset, timeout, abort). */
export class ConnectionError extends PayMeshError {
  /** True when the request was aborted because the SDK timeout elapsed. */
  readonly timedOut: boolean;
  constructor(init: PayMeshErrorInit & { timedOut?: boolean }) {
    super(init);
    this.timedOut = init.timedOut ?? false;
  }
}
/** Webhook signature or timestamp verification failed (or the payload was not valid JSON). */
export class SignatureVerificationError extends PayMeshError {}

export const IDEMPOTENCY_CODES = new Set([
  "idempotency_key_reused",
  "idempotency_request_in_progress",
  "idempotency_key_required",
]);

/** Status/code combinations the SDK retries automatically (spec 13.1 #4). */
export function isRetryableStatus(status: number, code: string | undefined): boolean {
  if (status === 409) return code === "idempotency_request_in_progress";
  return status === 429 || status >= 500;
}

/** Build the typed error for a non-2xx response. */
export function errorFromResponse(status: number, headers: Headers, rawBody: string): PayMeshError {
  let parsed: unknown = undefined;
  try {
    parsed = rawBody ? JSON.parse(rawBody) : undefined;
  } catch {
    parsed = undefined;
  }
  const body: ErrorBody =
    parsed && typeof parsed === "object" && (parsed as { error?: unknown }).error && typeof (parsed as { error?: unknown }).error === "object"
      ? ((parsed as { error: ErrorBody }).error)
      : {};
  const type = body.type;
  const code = body.code;
  const init: PayMeshErrorInit = {
    message: body.message ?? (rawBody ? `HTTP ${status}: ${rawBody.slice(0, 200)}` : `HTTP ${status}`),
    type,
    code,
    param: body.param,
    requestId: body.request_id ?? headers.get("paymesh-request-id") ?? undefined,
    retryable: typeof body.retryable === "boolean" ? body.retryable : isRetryableStatus(status, code),
    statusCode: status,
    docUrl: body.doc_url,
    provider: body.provider,
    details: body.details,
    raw: parsed,
    rawBody,
    headers,
  };
  if (code && IDEMPOTENCY_CODES.has(code)) return new IdempotencyError(init);
  if (status === 401 || type === "authentication_error") return new AuthenticationError(init);
  if (status === 403 || type === "permission_error") return new PermissionError(init);
  if (status === 429 || type === "rate_limit_error") return new RateLimitError(init);
  if (status === 402 || type === "payment_error") return new PaymentError(init);
  if ([400, 404, 409, 413, 422].includes(status) || type === "invalid_request_error") {
    return new InvalidRequestError(init);
  }
  return new APIError(init);
}

import { DEFAULT_API_VERSION, VERSION } from "./version.js";
import { ConnectionError, PayMeshError, errorFromResponse, isRetryableStatus } from "./errors.js";
import { encodeQuery } from "./query.js";

export type HttpMethod = "GET" | "POST" | "PUT" | "PATCH" | "DELETE";

/** Client-wide configuration. */
export interface PayMeshOptions {
  /** Server origin, e.g. `http://localhost:8080` (a trailing `/v1` is accepted and stripped). Default `http://localhost:8080`. */
  baseUrl?: string;
  /** `PayMesh-Version` sent with every request. Default `2026-12-01`. */
  apiVersion?: string;
  /** Maximum automatic retries per call (connection errors, 409 in-progress, 429, 5xx). Default 2. */
  maxRetries?: number;
  /** Timeout for GET requests in milliseconds. Default 10 000. */
  readTimeout?: number;
  /** Timeout for POST/PUT/PATCH/DELETE requests in milliseconds. Default 30 000. */
  writeTimeout?: number;
  /** Default `PayMesh-Tenant` (platform keys acting on a sub-tenant). */
  tenant?: string;
  /** Extra headers sent with every request. */
  headers?: Record<string, string>;
  /** Custom `fetch` implementation (defaults to `globalThis.fetch`). */
  fetch?: typeof fetch;
  /** Base delay for exponential backoff in milliseconds. Default 500. */
  retryBaseDelay?: number;
  /** Maximum backoff delay in milliseconds. Default 8 000. */
  retryMaxDelay?: number;
  /** Override how the SDK waits between retries (useful in tests). */
  sleep?: (ms: number) => Promise<void>;
  /**
   * Allow a plain `http://` base URL for a host other than localhost, 127.0.0.1 or ::1. Off by
   * default: the secret key would travel in the clear. Only for a trusted network.
   */
  allowInsecureHttp?: boolean;
}

/** Per-call options; always the last argument of a resource method. */
export interface RequestOptions {
  /** Idempotency key for mutating calls. Generated (UUID v4) when omitted and reused on retries. */
  idempotencyKey?: string;
  /** Override `PayMesh-Version` for this call. */
  apiVersion?: string;
  /** Timeout in milliseconds for this call (each attempt). */
  timeout?: number;
  /** `PayMesh-Tenant` for this call (platform act-as, requires `platform:act_as`). */
  tenant?: string;
  /** Extra headers for this call. */
  headers?: Record<string, string>;
  /** Override the client's `maxRetries` for this call. */
  maxRetries?: number;
  /** Abort the call (no further retries once aborted). */
  signal?: AbortSignal;
}

/** Metadata about the HTTP exchange that produced a result. */
export interface ResponseMeta {
  status: number;
  headers: Headers;
  requestId: string | undefined;
  /** The Idempotency-Key that was sent (generated or caller supplied). */
  idempotencyKey: string | undefined;
  /** True when the server replayed a stored response (`PayMesh-Idempotent-Replayed: true`). */
  idempotentReplayed: boolean;
  /** Number of HTTP attempts made (1 + retries). */
  attempts: number;
}

/** A resource result with non-enumerable `lastResponse` metadata attached. */
export type WithResponse<T> = T & { readonly lastResponse: ResponseMeta };

export interface RequestSpec {
  method: HttpMethod;
  path: string;
  query?: Record<string, unknown> | undefined;
  body?: unknown;
}

const DEFAULT_BASE_URL = "http://localhost:8080";
const MAX_RETRY_AFTER_MS = 60_000;

export function uuidv4(): string {
  const c = (globalThis as { crypto?: Crypto }).crypto;
  if (c && typeof c.randomUUID === "function") return c.randomUUID();
  const b = new Uint8Array(16);
  if (c && typeof c.getRandomValues === "function") c.getRandomValues(b);
  else for (let i = 0; i < 16; i++) b[i] = Math.floor(Math.random() * 256);
  b[6] = (b[6]! & 0x0f) | 0x40;
  b[8] = (b[8]! & 0x3f) | 0x80;
  const h = Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
}

/** Parse `Retry-After` (delta-seconds or HTTP-date) into milliseconds. */
export function parseRetryAfter(value: string | null, now: number = Date.now()): number | undefined {
  if (value == null || value.trim() === "") return undefined;
  const trimmed = value.trim();
  if (/^\d+(\.\d+)?$/.test(trimmed)) return Number(trimmed) * 1000;
  const date = Date.parse(trimmed);
  if (Number.isNaN(date)) return undefined;
  return Math.max(0, date - now);
}

function defaultSleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function normaliseBaseUrl(url: string): string {
  let u = url.trim().replace(/\/+$/, "");
  if (u.endsWith("/v1")) u = u.slice(0, -3);
  return u;
}

/** Refuse plain http:// for a remote host unless the caller opted out. */
function checkBaseUrl(url: string, allowInsecureHttp: boolean): void {
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    throw new PayMeshError({ message: `PayMesh: invalid baseUrl ${JSON.stringify(url)}` });
  }
  if (u.protocol === "https:") return;
  if (u.protocol !== "http:") throw new PayMeshError({ message: `PayMesh: invalid baseUrl ${JSON.stringify(url)}` });
  if (allowInsecureHttp || ["localhost", "127.0.0.1", "[::1]"].includes(u.hostname)) return;
  throw new PayMeshError({
    message: `PayMesh: baseUrl ${JSON.stringify(url)} uses plain http for a remote host; use https (or allowInsecureHttp)`,
  });
}

/** HTTP transport shared by all resources: auth, headers, idempotency, retries, timeouts, errors. */
export class ApiClient {
  readonly baseUrl: string;
  readonly apiVersion: string;
  readonly maxRetries: number;
  readonly readTimeout: number;
  readonly writeTimeout: number;
  readonly tenant: string | undefined;
  private readonly apiKey: string;
  private readonly defaultHeaders: Record<string, string>;
  private readonly fetchImpl: typeof fetch;
  private readonly retryBaseDelay: number;
  private readonly retryMaxDelay: number;
  private readonly sleep: (ms: number) => Promise<void>;

  constructor(apiKey: string, options: PayMeshOptions = {}) {
    if (!apiKey) throw new PayMeshError({ message: "PayMesh: an API key is required (e.g. sk_test_...)" });
    this.apiKey = apiKey;
    this.baseUrl = normaliseBaseUrl(options.baseUrl ?? DEFAULT_BASE_URL);
    checkBaseUrl(this.baseUrl, options.allowInsecureHttp ?? false);
    this.apiVersion = options.apiVersion ?? DEFAULT_API_VERSION;
    this.maxRetries = Math.max(0, options.maxRetries ?? 2);
    this.readTimeout = options.readTimeout ?? 10_000;
    this.writeTimeout = options.writeTimeout ?? 30_000;
    this.tenant = options.tenant;
    this.defaultHeaders = { ...(options.headers ?? {}) };
    const f = options.fetch ?? (globalThis as { fetch?: typeof fetch }).fetch;
    if (!f) throw new PayMeshError({ message: "PayMesh: no fetch implementation available; pass options.fetch" });
    this.fetchImpl = f;
    this.retryBaseDelay = options.retryBaseDelay ?? 500;
    this.retryMaxDelay = options.retryMaxDelay ?? 8_000;
    this.sleep = options.sleep ?? defaultSleep;
  }

  /** Delay before retry number `retryIndex` (0-based): Retry-After if sane, else full jitter. */
  retryDelay(retryIndex: number, headers?: Headers): number {
    const ra = headers ? parseRetryAfter(headers.get("retry-after")) : undefined;
    if (ra !== undefined && ra >= 0 && ra <= MAX_RETRY_AFTER_MS) return ra;
    const cap = Math.min(this.retryMaxDelay, this.retryBaseDelay * 2 ** retryIndex);
    return Math.random() * cap;
  }

  /** Perform a request and return the parsed JSON body with `lastResponse` attached. */
  async request<T>(spec: RequestSpec, options: RequestOptions = {}): Promise<WithResponse<T>> {
    const { method } = spec;
    const mutating = method !== "GET";
    const idempotencyKey = mutating ? options.idempotencyKey ?? uuidv4() : undefined;
    const qs = encodeQuery(spec.query);
    const url = `${this.baseUrl}${spec.path}${qs ? `?${qs}` : ""}`;

    let payload: string | undefined;
    if (spec.body !== undefined) payload = JSON.stringify(spec.body);
    else if (method === "POST" || method === "PUT" || method === "PATCH") payload = "{}";

    const headers: Record<string, string> = {
      Accept: "application/json",
      "User-Agent": `paymesh-node/${VERSION}`,
      "PayMesh-Client": `node/${VERSION}`,
      ...this.defaultHeaders,
      Authorization: `Bearer ${this.apiKey}`,
      "PayMesh-Version": options.apiVersion ?? this.apiVersion,
    };
    const tenant = options.tenant ?? this.tenant;
    if (tenant) headers["PayMesh-Tenant"] = tenant;
    if (payload !== undefined) headers["Content-Type"] = "application/json";
    if (idempotencyKey) headers["Idempotency-Key"] = idempotencyKey;
    Object.assign(headers, options.headers ?? {});

    const timeout = options.timeout ?? (mutating ? this.writeTimeout : this.readTimeout);
    const maxRetries = Math.max(0, options.maxRetries ?? this.maxRetries);

    for (let attempt = 0; ; attempt++) {
      if (options.signal?.aborted) {
        throw new ConnectionError({ message: "PayMesh: request aborted", code: "aborted", cause: options.signal.reason });
      }
      const controller = new AbortController();
      let timedOut = false;
      const timer = setTimeout(() => {
        timedOut = true;
        controller.abort();
      }, timeout);
      const onAbort = (): void => controller.abort();
      options.signal?.addEventListener("abort", onAbort, { once: true });

      let status: number;
      let resHeaders: Headers;
      let text: string;
      try {
        const res = await this.fetchImpl(url, {
          method,
          headers,
          body: payload,
          signal: controller.signal,
          redirect: "manual",
        } as RequestInit);
        status = res.status;
        resHeaders = res.headers;
        text = await res.text();
      } catch (err) {
        clearTimeout(timer);
        options.signal?.removeEventListener("abort", onAbort);
        if (options.signal?.aborted && !timedOut) {
          throw new ConnectionError({ message: "PayMesh: request aborted", code: "aborted", cause: err });
        }
        const connErr = new ConnectionError({
          message: timedOut
            ? `PayMesh: request timed out after ${timeout} ms (${method} ${spec.path})`
            : `PayMesh: connection error (${method} ${spec.path}): ${(err as Error)?.message ?? String(err)}`,
          code: timedOut ? "timeout" : "connection_error",
          retryable: true,
          timedOut,
          cause: err,
        });
        if (attempt < maxRetries) {
          await this.sleep(this.retryDelay(attempt));
          continue;
        }
        throw connErr;
      }
      clearTimeout(timer);
      options.signal?.removeEventListener("abort", onAbort);

      if (status >= 200 && status < 300) {
        let data: unknown = {};
        if (text) {
          try {
            data = JSON.parse(text);
          } catch (err) {
            throw new PayMeshError({
              message: `PayMesh: invalid JSON in ${status} response`,
              statusCode: status,
              rawBody: text,
              headers: resHeaders,
              requestId: resHeaders.get("paymesh-request-id") ?? undefined,
              cause: err,
            });
          }
        }
        const meta: ResponseMeta = {
          status,
          headers: resHeaders,
          requestId: resHeaders.get("paymesh-request-id") ?? undefined,
          idempotencyKey,
          idempotentReplayed: resHeaders.get("paymesh-idempotent-replayed") === "true",
          attempts: attempt + 1,
        };
        if (data === null || typeof data !== "object") data = { value: data };
        Object.defineProperty(data, "lastResponse", { value: meta, enumerable: false, configurable: true });
        return data as WithResponse<T>;
      }

      const error = errorFromResponse(status, resHeaders, text);
      if (attempt < maxRetries && isRetryableStatus(status, error.code)) {
        await this.sleep(this.retryDelay(attempt, resHeaders));
        continue;
      }
      throw error;
    }
  }
}

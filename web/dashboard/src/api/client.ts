import { ApiError } from './errors';
import type { Environment, ErrorEnvelope, SessionResponse } from './types';

export type QueryValue = string | number | boolean | null | undefined | ReadonlyArray<string | number>;
export type Query = Record<string, QueryValue>;

export interface RequestOptions {
  query?: Query;
  /** JSON body. */
  body?: unknown;
  /** Multipart body (file uploads). Mutually exclusive with `body`. */
  formData?: FormData;
  /**
   * Idempotency key for mutating requests. When omitted on a non-GET request a fresh key is
   * generated. Callers that want "same key on retry of the same user action" pass one in
   * (see `useApiMutation`). The key is always reused for automatic retries (re-auth, CSRF refresh).
   */
  idempotencyKey?: string;
  signal?: AbortSignal;
  /** Do not trigger the global 401 handler (login/session probing). */
  skipAuthRedirect?: boolean;
  /** Do not trigger the re-auth dialog on 403 reauthentication_required. */
  skipReauth?: boolean;
  /** Return the raw Response (downloads). */
  raw?: boolean;
}

/** Returns a resolved `true` when the user re-authenticated, `false` when they cancelled. */
export type ReauthHandler = (error: ApiError) => Promise<boolean>;

const SAFE_METHODS = new Set(['GET', 'HEAD', 'OPTIONS']);

export function createIdempotencyKey(): string {
  const c = globalThis.crypto;
  if (c && typeof c.randomUUID === 'function') return c.randomUUID();
  // RFC 4122 v4 from getRandomValues (older browsers).
  const b = new Uint8Array(16);
  c.getRandomValues(b);
  b[6] = (b[6]! & 0x0f) | 0x40;
  b[8] = (b[8]! & 0x3f) | 0x80;
  const h = Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
}

export function buildQueryString(query?: Query): string {
  if (!query) return '';
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(query)) {
    if (value === undefined || value === null || value === '') continue;
    if (Array.isArray(value)) {
      for (const v of value) params.append(key, String(v));
    } else {
      params.append(key, String(value));
    }
  }
  const s = params.toString();
  return s ? `?${s}` : '';
}

/**
 * Cookie-session API client for the dashboard.
 *
 * - `credentials: 'same-origin'` so the HttpOnly `paymesh_session` cookie is sent.
 * - `X-CSRF-Token` on every non-GET (token kept in memory only).
 * - `PayMesh-Tenant` / `PayMesh-Environment` select the context.
 * - `Idempotency-Key` on every mutating request.
 * - 403 reauthentication_required → re-auth dialog → retry with the same key.
 * - 403 csrf_token_invalid → refresh session → retry once, unless somebody else is signed in now.
 * - 401 → global unauthorized handler (sign in again over the page) → retry with the same key.
 * - 403 password_change_required / mfa_enrollment_required → session gate handler (re-reads the
 *   session so the gate screen appears).
 */
export class ApiClient {
  csrfToken: string | null = null;
  tenantId: string | null = null;
  environment: Environment = 'test';
  /** The signed-in user the page belongs to. */
  userId: string | null = null;
  /** The session ended. Resolves true once the same user has signed in again. */
  onUnauthorized: (() => Promise<boolean> | void) | null = null;
  /** Another user signed in in this browser (in another tab). */
  onUserChanged: ((s: SessionResponse) => void) | null = null;
  /** Called when a request is refused because the session must pass a gate first. */
  onSessionGate: ((code: string) => void) | null = null;
  reauthHandler: ReauthHandler | null = null;

  constructor(
    private readonly baseUrl = '',
    private readonly fetchImpl: typeof fetch = (...args) => globalThis.fetch(...args),
  ) {}

  setContext(ctx: { tenantId?: string | null; environment?: Environment }): void {
    if (ctx.tenantId !== undefined) this.tenantId = ctx.tenantId;
    if (ctx.environment !== undefined) this.environment = ctx.environment;
  }

  reset(): void {
    this.csrfToken = null;
    this.userId = null;
    this.tenantId = null;
    this.environment = 'test';
  }

  get<T>(path: string, opts: Omit<RequestOptions, 'body' | 'formData' | 'idempotencyKey'> = {}): Promise<T> {
    return this.request<T>('GET', path, opts);
  }
  post<T>(path: string, body?: unknown, opts: RequestOptions = {}): Promise<T> {
    return this.request<T>('POST', path, { ...opts, body: body ?? opts.body });
  }
  put<T>(path: string, body?: unknown, opts: RequestOptions = {}): Promise<T> {
    return this.request<T>('PUT', path, { ...opts, body });
  }
  patch<T>(path: string, body?: unknown, opts: RequestOptions = {}): Promise<T> {
    return this.request<T>('PATCH', path, { ...opts, body });
  }
  delete<T>(path: string, opts: RequestOptions = {}): Promise<T> {
    return this.request<T>('DELETE', path, opts);
  }

  async request<T>(method: string, path: string, opts: RequestOptions = {}): Promise<T> {
    const upper = method.toUpperCase();
    const mutating = !SAFE_METHODS.has(upper);
    // Fix the key once for this logical request so every automatic retry reuses it.
    const idempotencyKey = mutating ? (opts.idempotencyKey ?? createIdempotencyKey()) : undefined;

    let csrfRetried = false;
    let signedInAgain = false;
    let reauthRetried = false;
    for (;;) {
      const res = await this.send(upper, path, opts, idempotencyKey);
      if (res.ok) {
        if (opts.raw) return res as unknown as T;
        if (res.status === 204) return undefined as T;
        const text = await res.text();
        return (text ? JSON.parse(text) : undefined) as T;
      }

      const err = await toApiError(res);

      if (err.status === 401) {
        if (!opts.skipAuthRedirect && !signedInAgain && (await this.onUnauthorized?.())) {
          signedInAgain = true;
          continue;
        }
        throw err;
      }
      if (err.status === 403 && err.code === 'csrf_token_invalid' && !csrfRetried && mutating) {
        csrfRetried = true;
        if (await this.refreshCsrf()) continue;
        throw err;
      }
      if (err.isSessionGate) {
        this.onSessionGate?.(err.code);
        throw err;
      }
      if (err.isReauthRequired && !opts.skipReauth && !reauthRetried && this.reauthHandler) {
        reauthRetried = true;
        const ok = await this.reauthHandler(err);
        if (ok) continue;
        throw err;
      }
      throw err;
    }
  }

  private async send(method: string, path: string, opts: RequestOptions, idempotencyKey?: string): Promise<Response> {
    const headers: Record<string, string> = { Accept: 'application/json' };
    if (this.tenantId) headers['PayMesh-Tenant'] = this.tenantId;
    headers['PayMesh-Environment'] = this.environment;
    if (!SAFE_METHODS.has(method)) {
      if (this.csrfToken) headers['X-CSRF-Token'] = this.csrfToken;
      if (idempotencyKey) headers['Idempotency-Key'] = idempotencyKey;
    }
    let body: BodyInit | undefined;
    if (opts.formData) {
      body = opts.formData; // browser sets multipart boundary
    } else if (opts.body !== undefined) {
      headers['Content-Type'] = 'application/json';
      body = JSON.stringify(opts.body);
    }
    try {
      return await this.fetchImpl(`${this.baseUrl}${path}${buildQueryString(opts.query)}`, {
        method,
        headers,
        body,
        credentials: 'same-origin',
        signal: opts.signal,
        cache: 'no-store',
      });
    } catch (e) {
      if (e instanceof DOMException && e.name === 'AbortError') throw e;
      throw new ApiError(0, {
        type: 'api_error',
        code: 'network_error',
        message: 'Could not reach the PayMesh server. Check your connection and try again.',
        retryable: true,
      });
    }
  }

  /** Re-fetches the session to obtain a fresh CSRF token. */
  async refreshCsrf(): Promise<boolean> {
    try {
      const s = await this.get<SessionResponse>('/v1/auth/session', { skipAuthRedirect: true });
      if (this.userId && s.user.id !== this.userId) {
        this.onUserChanged?.(s); // never act as somebody else
        return false;
      }
      this.csrfToken = s.csrf_token;
      return true;
    } catch {
      return false;
    }
  }
}

async function toApiError(res: Response): Promise<ApiError> {
  const requestId = res.headers.get('PayMesh-Request-Id');
  let body: Partial<ErrorEnvelope['error']> = {};
  try {
    const text = await res.text();
    if (text) {
      const parsed = JSON.parse(text) as Partial<ErrorEnvelope>;
      if (parsed && typeof parsed === 'object' && parsed.error) body = parsed.error;
    }
  } catch {
    // non-JSON error body (proxy, HTML error page): fall through with defaults
  }
  if (!body.message) body = { ...body, message: defaultMessage(res.status) };
  return new ApiError(res.status, body, requestId);
}

function defaultMessage(status: number): string {
  if (status === 401) return 'Your session has expired. Please sign in again.';
  if (status === 403) return 'You do not have permission to do this.';
  if (status === 404) return 'Not found.';
  if (status === 413) return 'The request is too large.';
  if (status === 429) return 'Too many requests. Please wait a moment and retry.';
  if (status >= 500) return 'PayMesh had a problem processing this request. It is safe to retry.';
  return `Request failed (${status}).`;
}

/** Shared client used by the app. Tests construct their own instances. */
export const api = new ApiClient();
